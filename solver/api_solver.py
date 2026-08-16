import os
import sys
import time
import uuid
import random
import logging
import re
import asyncio
from typing import Optional, Union
import argparse
from quart import Quart, request, jsonify
from camoufox.async_api import AsyncCamoufox
from patchright.async_api import async_playwright
from db_results import init_db, save_result, load_result, cleanup_old_results
from browser_configs import browser_config
from rich.console import Console
from rich.panel import Panel
from rich.text import Text
from rich.align import Align
from rich import box



COLORS = {
    'MAGENTA': '\033[35m',
    'BLUE': '\033[34m',
    'GREEN': '\033[32m',
    'YELLOW': '\033[33m',
    'RED': '\033[31m',
    'RESET': '\033[0m',
}


class CustomLogger(logging.Logger):
    @staticmethod
    def format_message(level, color, message):
        timestamp = time.strftime('%H:%M:%S')
        return f"[{timestamp}] [{COLORS.get(color)}{level}{COLORS.get('RESET')}] -> {message}"

    def debug(self, message, *args, **kwargs):
        super().debug(self.format_message('DEBUG', 'MAGENTA', message), *args, **kwargs)

    def info(self, message, *args, **kwargs):
        super().info(self.format_message('INFO', 'BLUE', message), *args, **kwargs)

    def success(self, message, *args, **kwargs):
        super().info(self.format_message('SUCCESS', 'GREEN', message), *args, **kwargs)

    def warning(self, message, *args, **kwargs):
        super().warning(self.format_message('WARNING', 'YELLOW', message), *args, **kwargs)

    def error(self, message, *args, **kwargs):
        super().error(self.format_message('ERROR', 'RED', message), *args, **kwargs)


logging.setLoggerClass(CustomLogger)
logger: CustomLogger = logging.getLogger("TurnstileAPIServer")  # type: ignore
logger.setLevel(logging.DEBUG)
handler = logging.StreamHandler(sys.stdout)
logger.addHandler(handler)


def _mask_proxy(proxy: object) -> str:
    """Mask proxy passwords before they enter standalone solver logs or errors."""
    text = str(proxy or "").strip()
    if not text:
        return ""
    masked_url = re.sub(
        r"(?i)([a-z][a-z0-9+.-]*://[^/\s:@]+:)[^@\s/]+@",
        lambda m: m.group(1) + "***@",
        text,
    )
    if masked_url != text:
        return masked_url
    parts = text.split(":")
    if len(parts) == 5:
        return ":".join([*parts[:4], "***"])
    return text


# /execute 在解题页面上下文里用浏览器真实网络栈调上游 API 的脚本。
# token 按调用方指定位置（body/header/query）自动注入；body/headers/set-cookie 不落 solver 日志。
_EXECUTE_FETCH_JS = """
async (spec) => {
  const method = (spec.method || 'POST').toUpperCase();
  const headers = {...(spec.headers || {})};
  let url = spec.url;
  let payload = spec.body;

  // token 自动注入（token_field 完全由调用方指定，solver 不做渠道特判）
  if (spec.token_in === 'header') {
    headers[spec.token_field] = spec.token;
  } else if (spec.token_in === 'query') {
    url += (url.includes('?') ? '&' : '?') + spec.token_field + '=' + encodeURIComponent(spec.token);
  } else if (spec.token_in === 'body') {
    if (payload && typeof payload === 'object' && !Array.isArray(payload)) {
      payload = {...payload, [spec.token_field]: spec.token};
    }
  }

  let body = undefined;
  if (method === 'GET' || method === 'HEAD') {
    body = undefined;
  } else if (spec.body_type === 'form') {
    body = new URLSearchParams(payload || {}).toString();
    if (!headers['content-type']) headers['content-type'] = 'application/x-www-form-urlencoded;charset=UTF-8';
  } else if (spec.body_type === 'json') {
    body = JSON.stringify(payload ?? {});
    if (!headers['content-type']) headers['content-type'] = 'application/json';
  } else {
    // text
    body = (payload === undefined || payload === null) ? undefined : String(payload);
  }

  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), spec.timeout_ms);
  try {
    const resp = await fetch(url, {method, headers, body, signal: controller.signal});
    const text = await resp.text();
    let body_out = text;
    const ct = (resp.headers.get('content-type') || '').toLowerCase();
    if (ct.includes('json')) {
      try { body_out = JSON.parse(text); } catch (_) { body_out = text; }
    }
    const hdrs = {};
    resp.headers.forEach((v, k) => { hdrs[k] = v; });
    if (typeof resp.headers.getSetCookie === 'function') {
      try { hdrs['set-cookie'] = resp.headers.getSetCookie(); } catch (_) {}
    }
    return {status: resp.status, headers: hdrs, body: body_out, body_type: ct.includes('json') ? 'json' : 'text'};
  } finally {
    clearTimeout(timer);
  }
}
"""


class TurnstileAPIServer:

    def __init__(self, headless: bool, useragent: Optional[str], debug: bool, browser_type: str, thread: int, proxy_support: bool, use_random_config: bool = False, browser_name: Optional[str] = None, browser_version: Optional[str] = None):
        self.app = Quart(__name__)
        self.debug = debug
        self.browser_type = browser_type
        self.headless = headless
        self.thread_count = thread
        self.proxy_support = proxy_support
        self.browser_pool = asyncio.Queue()
        self.use_random_config = use_random_config
        self.browser_name = browser_name
        self.browser_version = browser_version
        self.console = Console()
        # Kept so a dead pool browser can be relaunched without restarting the process.
        self._playwright = None
        self._camoufox = None
        self._browser_relaunch_lock = asyncio.Lock()

        # Solver 健康度统计（滑动窗口 100）
        self.solve_stats = {"total": 0, "successes": 0, "failures": 0}
        self.solve_recent = []  # last 100 results, True/False
        self.solve_counted = set()  # task_ids 已计数（避免 poll 重复）

        # Initialize useragent and sec_ch_ua attributes
        self.useragent = useragent
        self.sec_ch_ua = None
        
        
        if self.browser_type in ['chromium', 'chrome', 'msedge']:
            if browser_name and browser_version:
                config = browser_config.get_browser_config(browser_name, browser_version)
                if config:
                    useragent, sec_ch_ua = config
                    self.useragent = useragent
                    self.sec_ch_ua = sec_ch_ua
            elif useragent:
                self.useragent = useragent
            else:
                browser, version, useragent, sec_ch_ua = browser_config.get_random_browser_config(self.browser_type)
                self.browser_name = browser
                self.browser_version = version
                self.useragent = useragent
                self.sec_ch_ua = sec_ch_ua
        
        self.browser_args = []
        if self.useragent:
            self.browser_args.append(f"--user-agent={self.useragent}")

        self._setup_routes()

    def display_welcome(self):
        """Displays welcome screen with logo."""
        self.console.clear()
        
        combined_text = Text()
        combined_text.append("\n🧩 Turnstile Solver", style="bold white")
        combined_text.append("\nJoveMage — Camoufox/Patchright 浏览器池", style="cyan")
        combined_text.append("\n")

        info_panel = Panel(
            Align.left(combined_text),
            title="[bold blue]Turnstile Solver[/bold blue]",
            subtitle="[bold magenta]JoveMage[/bold magenta]",
            box=box.ROUNDED,
            border_style="bright_blue",
            padding=(0, 1),
            width=50
        )

        self.console.print(info_panel)
        self.console.print()




    def _setup_routes(self) -> None:
        """Set up the application routes."""
        self.app.before_serving(self._startup)
        self.app.route('/turnstile', methods=['GET'])(self.process_turnstile)
        self.app.route('/result', methods=['GET'])(self.get_result)
        self.app.route('/execute', methods=['POST'])(self.process_execute)
        self.app.route('/health', methods=['GET'])(self.health_check)
        self.app.route('/health/stats', methods=['GET'])(self.health_stats)
        self.app.route('/')(self.index)
        

    async def _startup(self) -> None:
        """Initialize the browser and page pool on startup."""
        self.display_welcome()
        logger.info("Starting browser initialization")
        try:
            await init_db()
            await self._initialize_browser()
            
            # Запускаем периодическую очистку старых результатов
            asyncio.create_task(self._periodic_cleanup())
            
        except Exception as e:
            logger.error(f"Failed to initialize browser: {str(e)}")
            raise

    async def _initialize_browser(self) -> None:
        """Initialize the browser and create the page pool."""
        if self.browser_type in ['chromium', 'chrome', 'msedge']:
            self._playwright = await async_playwright().start()
        elif self.browser_type == "camoufox":
            self._camoufox = AsyncCamoufox(headless=self.headless)

        browser_configs = []
        for _ in range(self.thread_count):
            if self.browser_type in ['chromium', 'chrome', 'msedge']:
                if self.use_random_config:
                    browser, version, useragent, sec_ch_ua = browser_config.get_random_browser_config(self.browser_type)
                elif self.browser_name and self.browser_version:
                    config = browser_config.get_browser_config(self.browser_name, self.browser_version)
                    if config:
                        useragent, sec_ch_ua = config
                        browser = self.browser_name
                        version = self.browser_version
                    else:
                        browser, version, useragent, sec_ch_ua = browser_config.get_random_browser_config(self.browser_type)
                else:
                    browser = getattr(self, 'browser_name', 'custom')
                    version = getattr(self, 'browser_version', 'custom')
                    useragent = self.useragent
                    sec_ch_ua = getattr(self, 'sec_ch_ua', '')
            else:
                # camoufox / others: no fingerprint pool needed
                browser = self.browser_type
                version = 'custom'
                useragent = self.useragent
                sec_ch_ua = getattr(self, 'sec_ch_ua', '')

            browser_configs.append({
                'browser_name': browser,
                'browser_version': version,
                'useragent': useragent,
                'sec_ch_ua': sec_ch_ua
            })

        for i in range(self.thread_count):
            config = browser_configs[i]
            browser = await self._launch_browser(config)
            if browser:
                await self.browser_pool.put((i + 1, browser, config))
                if self.debug:
                    logger.info(
                        f"Browser {i + 1} initialized successfully with "
                        f"{config['browser_name']} {config['browser_version']}"
                    )

        logger.info(f"Browser pool initialized with {self.browser_pool.qsize()} browsers")

        if self.use_random_config:
            logger.info(f"Each browser in pool received random configuration")
        elif self.browser_name and self.browser_version:
            logger.info(f"All browsers using configuration: {self.browser_name} {self.browser_version}")
        else:
            logger.info("Using custom configuration")

        if self.debug:
            for i, config in enumerate(browser_configs):
                logger.debug(f"Browser {i+1} config: {config['browser_name']} {config['browser_version']}")
                logger.debug(f"Browser {i+1} User-Agent: {config['useragent']}")
                logger.debug(f"Browser {i+1} Sec-CH-UA: {config['sec_ch_ua']}")

    async def _launch_browser(self, browser_config_item: dict):
        """Launch one browser instance for the configured backend."""
        browser_args = [
            "--window-position=0,0",
            "--force-device-scale-factor=1",
        ]
        ua = browser_config_item.get("useragent")
        if ua:
            browser_args.append(f"--user-agent={ua}")

        if self.browser_type in ['chromium', 'chrome', 'msedge']:
            if not self._playwright:
                self._playwright = await async_playwright().start()
            launch_kwargs = {
                "headless": self.headless,
                "args": browser_args,
            }
            # stock chromium from patchright: do not pass channel="chromium"
            if self.browser_type in ("chrome", "msedge"):
                launch_kwargs["channel"] = self.browser_type
            return await self._playwright.chromium.launch(**launch_kwargs)

        if self.browser_type == "camoufox":
            if self._camoufox is None:
                self._camoufox = AsyncCamoufox(headless=self.headless)
            return await self._camoufox.start()

        return None

    @staticmethod
    def _is_driver_dead_error(err) -> bool:
        """True when Playwright/Camoufox driver or browser process is already gone."""
        msg = str(err or "").lower()
        needles = (
            "connection closed while reading from the driver",
            "browser has been closed",
            "target closed",
            "target page, context or browser has been closed",
            "browser closed",
            "protocol error",
            "pipe closed",
        )
        if any(n in msg for n in needles):
            return True
        return ("driver" in msg and ("closed" in msg or "connection" in msg)) or (
            "websocket" in msg and "closed" in msg
        )

    async def _safe_close_browser(self, browser, index: int) -> None:
        if browser is None:
            return
        try:
            close = getattr(browser, "close", None)
            if close is not None:
                await close()
        except Exception as e:
            if self.debug:
                logger.debug(f"Browser {index}: ignore close error: {str(e)[:160]}")

    async def _relaunch_browser(self, index: int, browser_config_item: dict, old_browser=None):
        """
        Replace a dead browser in the pool slot.
        Always returns (browser, config); raises if relaunch itself fails.
        """
        async with self._browser_relaunch_lock:
            await self._safe_close_browser(old_browser, index)
            browser = await self._launch_browser(browser_config_item)
            if browser is None:
                raise RuntimeError(f"Browser {index}: relaunch returned None")
            logger.warning(f"Browser {index}: relaunched after disconnect/crash")
            return browser, browser_config_item

    async def _periodic_cleanup(self):
        """Periodic cleanup of old results every hour"""
        while True:
            try:
                await asyncio.sleep(3600)
                deleted_count = await cleanup_old_results(days_old=7)
                if deleted_count > 0:
                    logger.info(f"Cleaned up {deleted_count} old results")
            except Exception as e:
                logger.error(f"Error during periodic cleanup: {e}")

    async def _antishadow_inject(self, page):
        await page.add_init_script("""
          (function() {
            const originalAttachShadow = Element.prototype.attachShadow;
            Element.prototype.attachShadow = function(init) {
              const shadow = originalAttachShadow.call(this, init);
              if (init.mode === 'closed') {
                window.__lastClosedShadowRoot = shadow;
              }
              return shadow;
            };
          })();
        """)



    async def _optimized_route_handler(self, route):
        """Оптимизированный обработчик маршрутов для экономии ресурсов."""
        url = route.request.url
        resource_type = route.request.resource_type

        allowed_types = {'document', 'script', 'xhr', 'fetch'}

        allowed_domains = [
            'challenges.cloudflare.com',
            'static.cloudflareinsights.com',
            'cloudflare.com'
        ]
        
        if resource_type in allowed_types:
            await route.continue_()
        elif any(domain in url for domain in allowed_domains):
            await route.continue_() 
        else:
            await route.abort()

    async def _block_rendering(self, page):
        """Блокировка рендеринга для экономии ресурсов"""
        await page.route("**/*", self._optimized_route_handler)

    async def _unblock_rendering(self, page):
        """Разблокировка рендеринга"""
        await page.unroute("**/*", self._optimized_route_handler)

    async def _find_turnstile_elements(self, page, index: int):
        """Умная проверка всех возможных Turnstile элементов"""
        selectors = [
            '.cf-turnstile',
            '[data-sitekey]',
            'iframe[src*="turnstile"]',
            'iframe[title*="widget"]',
            'div[id*="turnstile"]',
            'div[class*="turnstile"]'
        ]
        
        elements = []
        for selector in selectors:
            try:
                # Безопасная проверка count()
                try:
                    count = await page.locator(selector).count()
                except Exception:
                    # Если count() дает ошибку, пропускаем этот селектор
                    continue
                    
                if count > 0:
                    elements.append((selector, count))
                    if self.debug:
                        logger.debug(f"Browser {index}: Found {count} elements with selector '{selector}'")
            except Exception as e:
                if self.debug:
                    logger.debug(f"Browser {index}: Selector '{selector}' failed: {str(e)}")
                continue
        
        return elements

    async def _find_and_click_checkbox(self, page, index: int):
        """Найти и кликнуть по чекбоксу Turnstile CAPTCHA внутри iframe"""
        try:
            # Пробуем разные селекторы iframe с защитой от ошибок
            iframe_selectors = [
                'iframe[src*="challenges.cloudflare.com"]',
                'iframe[src*="turnstile"]',
                'iframe[title*="widget"]'
            ]
            
            iframe_locator = None
            for selector in iframe_selectors:
                try:
                    test_locator = page.locator(selector).first
                    # Безопасная проверка count для iframe
                    try:
                        iframe_count = await test_locator.count()
                    except Exception:
                        iframe_count = 0
                        
                    if iframe_count > 0:
                        iframe_locator = test_locator
                        if self.debug:
                            logger.debug(f"Browser {index}: Found Turnstile iframe with selector: {selector}")
                        break
                except Exception as e:
                    if self.debug:
                        logger.debug(f"Browser {index}: Iframe selector '{selector}' failed: {str(e)}")
                    continue
            
            if iframe_locator:
                try:
                    # Получаем frame из iframe
                    iframe_element = await iframe_locator.element_handle()
                    frame = await iframe_element.content_frame()
                    
                    if frame:
                        # Ищем чекбокс внутри iframe
                        checkbox_selectors = [
                            'input[type="checkbox"]',
                            '.cb-lb input[type="checkbox"]',
                            'label input[type="checkbox"]'
                        ]
                        
                        for selector in checkbox_selectors:
                            try:
                                # Полностью избегаем locator.count() в iframe - используем альтернативный подход
                                try:
                                    # Пробуем кликнуть напрямую без count проверки
                                    checkbox = frame.locator(selector).first
                                    await checkbox.click(timeout=2000)
                                    if self.debug:
                                        logger.debug(f"Browser {index}: Successfully clicked checkbox in iframe with selector '{selector}'")
                                    return True
                                except Exception as click_e:
                                    # Если прямой клик не сработал, записываем в debug но не падаем
                                    if self.debug:
                                        logger.debug(f"Browser {index}: Direct checkbox click failed for '{selector}': {str(click_e)}")
                                    continue
                            except Exception as e:
                                if self.debug:
                                    logger.debug(f"Browser {index}: Iframe checkbox selector '{selector}' failed: {str(e)}")
                                continue
                    
                        # Если нашли iframe, но не смогли кликнуть чекбокс, пробуем клик по iframe
                        try:
                            if self.debug:
                                logger.debug(f"Browser {index}: Trying to click iframe directly as fallback")
                            await iframe_locator.click(timeout=1000)
                            return True
                        except Exception as e:
                            if self.debug:
                                logger.debug(f"Browser {index}: Iframe direct click failed: {str(e)}")
                
                except Exception as e:
                    if self.debug:
                        logger.debug(f"Browser {index}: Failed to access iframe content: {str(e)}")
            
        except Exception as e:
            if self.debug:
                logger.debug(f"Browser {index}: General iframe search failed: {str(e)}")
        
        return False

    async def _try_click_strategies(self, page, index: int):
        strategies = [
            ('checkbox_click', lambda: self._find_and_click_checkbox(page, index)),
            ('direct_widget', lambda: self._safe_click(page, '.cf-turnstile', index)),
            ('iframe_click', lambda: self._safe_click(page, 'iframe[src*="turnstile"]', index)),
            ('js_click', lambda: page.evaluate("document.querySelector('.cf-turnstile')?.click()")),
            ('sitekey_attr', lambda: self._safe_click(page, '[data-sitekey]', index)),
            ('any_turnstile', lambda: self._safe_click(page, '*[class*="turnstile"]', index)),
            ('xpath_click', lambda: self._safe_click(page, "//div[@class='cf-turnstile']", index))
        ]
        
        for strategy_name, strategy_func in strategies:
            try:
                result = await strategy_func()
                if result is True or result is None:  # None означает успех для большинства стратегий
                    if self.debug:
                        logger.debug(f"Browser {index}: Click strategy '{strategy_name}' succeeded")
                    return True
            except Exception as e:
                if self.debug:
                    logger.debug(f"Browser {index}: Click strategy '{strategy_name}' failed: {str(e)}")
                continue
        
        return False

    async def _safe_click(self, page, selector: str, index: int):
        """Полностью безопасный клик с максимальной защитой от ошибок"""
        try:
            # Пробуем кликнуть напрямую без count() проверки
            locator = page.locator(selector).first
            await locator.click(timeout=1000)
            return True
        except Exception as e:
            # Логируем ошибку только в debug режиме
            if self.debug and "Can't query n-th element" not in str(e):
                logger.debug(f"Browser {index}: Safe click failed for '{selector}': {str(e)}")
            return False

    async def _inject_captcha_directly(self, page, websiteKey: str, action: str = '', cdata: str = '', index: int = 0):
        """Inject CAPTCHA directly into the target website"""
        script = f"""
        // Remove any existing turnstile widgets first
        document.querySelectorAll('.cf-turnstile').forEach(el => el.remove());
        document.querySelectorAll('[data-sitekey]').forEach(el => el.remove());
        
        // Create turnstile widget directly on the page
        const captchaDiv = document.createElement('div');
        captchaDiv.className = 'cf-turnstile';
        captchaDiv.setAttribute('data-sitekey', '{websiteKey}');
        captchaDiv.setAttribute('data-callback', 'onTurnstileCallback');
        {f'captchaDiv.setAttribute("data-action", "{action}");' if action else ''}
        {f'captchaDiv.setAttribute("data-cdata", "{cdata}");' if cdata else ''}
        captchaDiv.style.position = 'fixed';
        captchaDiv.style.top = '20px';
        captchaDiv.style.left = '20px';
        captchaDiv.style.zIndex = '9999';
        captchaDiv.style.backgroundColor = 'white';
        captchaDiv.style.padding = '15px';
        captchaDiv.style.border = '2px solid #0f79af';
        captchaDiv.style.borderRadius = '8px';
        captchaDiv.style.boxShadow = '0 4px 12px rgba(0, 0, 0, 0.3)';
        
        // Add to body immediately
        document.body.appendChild(captchaDiv);
        
        // Load Turnstile script and render widget
        const loadTurnstile = () => {{
            const script = document.createElement('script');
            script.src = 'https://challenges.cloudflare.com/turnstile/v0/api.js';
            script.async = true;
            script.defer = true;
            script.onload = function() {{
                console.log('Turnstile script loaded');
                // Wait a bit for script to initialize
                setTimeout(() => {{
                    if (window.turnstile && window.turnstile.render) {{
                        try {{
                            window.turnstile.render(captchaDiv, {{
                                sitekey: '{websiteKey}',
                                {f'action: "{action}",' if action else ''}
                                {f'cdata: "{cdata}",' if cdata else ''}
                                callback: function(token) {{
                                    console.log('Turnstile solved with token:', token);
                                    // Create hidden input for token
                                    let tokenInput = document.querySelector('input[name="cf-turnstile-response"]');
                                    if (!tokenInput) {{
                                        tokenInput = document.createElement('input');
                                        tokenInput.type = 'hidden';
                                        tokenInput.name = 'cf-turnstile-response';
                                        document.body.appendChild(tokenInput);
                                    }}
                                    tokenInput.value = token;
                                }},
                                'error-callback': function(error) {{
                                    console.log('Turnstile error:', error);
                                }}
                            }});
                        }} catch (e) {{
                            console.log('Turnstile render error:', e);
                        }}
                    }} else {{
                        console.log('Turnstile API not available');
                    }}
                }}, 1000);
            }};
            script.onerror = function() {{
                console.log('Failed to load Turnstile script');
            }};
            document.head.appendChild(script);
        }};
        
        // Check if Turnstile is already loaded
        if (window.turnstile) {{
            console.log('Turnstile already loaded, rendering immediately');
            try {{
                window.turnstile.render(captchaDiv, {{
                    sitekey: '{websiteKey}',
                    {f'action: "{action}",' if action else ''}
                    {f'cdata: "{cdata}",' if cdata else ''}
                    callback: function(token) {{
                        console.log('Turnstile solved with token:', token);
                        let tokenInput = document.querySelector('input[name="cf-turnstile-response"]');
                        if (!tokenInput) {{
                            tokenInput = document.createElement('input');
                            tokenInput.type = 'hidden';
                            tokenInput.name = 'cf-turnstile-response';
                            document.body.appendChild(tokenInput);
                        }}
                        tokenInput.value = token;
                    }},
                    'error-callback': function(error) {{
                        console.log('Turnstile error:', error);
                    }}
                }});
            }} catch (e) {{
                console.log('Immediate render error:', e);
                loadTurnstile();
            }}
        }} else {{
            loadTurnstile();
        }}
        
        // Setup global callback
        window.onTurnstileCallback = function(token) {{
            console.log('Global turnstile callback executed:', token);
        }};
        """

        await page.evaluate(script)
        if self.debug:
            logger.debug(f"Browser {index}: Injected CAPTCHA directly into website with sitekey: {websiteKey}")

    def _is_browser_reusable(self, browser, index: int) -> bool:
        """
        Decide whether a browser instance can be returned to the pool.
        Browsers without is_connected() are treated as reusable.
        """
        if not hasattr(browser, "is_connected"):
            return True
        try:
            return bool(browser.is_connected())
        except Exception as e:
            if self.debug:
                logger.warning(f"Browser {index}: Cannot check browser state: {str(e)}")
            return False

    async def _create_browser_context(self, browser, context_options: dict, index: int):
        """
        Create a browser context with Camoufox/Firefox compatibility fallbacks.

        Newer Playwright injects viewport.isMobile into setDefaultViewport; Camoufox's
        protocol rejects that field and fails before any page load — which surfaces as
        CAPTCHA_FAIL / ERROR_CAPTCHA_UNSOLVABLE even though proxy wiring is correct.
        """
        opts = {k: v for k, v in (context_options or {}).items() if v is not None and v != ""}

        if self.browser_type != "camoufox":
            return await browser.new_context(**opts)

        # Camoufox path: try several option sets until one works.
        attempts = []
        # 1) no_viewport avoids Playwright default viewport payload with isMobile
        attempts.append({**opts, "no_viewport": True})
        # 2) explicit desktop viewport (width/height only)
        attempts.append({**opts, "viewport": {"width": 1280, "height": 720}})
        # 3) as-is
        attempts.append(dict(opts))
        # 4) proxy only
        if "proxy" in opts:
            attempts.append({"proxy": opts["proxy"], "no_viewport": True})
            attempts.append({"proxy": opts["proxy"]})
        # 5) empty context
        attempts.append({})

        last_err = None
        for i, attempt in enumerate(attempts):
            try:
                ctx = await browser.new_context(**attempt)
                logger.info(
                    f"Browser {index}: Camoufox context OK (attempt={i + 1}, keys={list(attempt.keys())})"
                )
                return ctx
            except Exception as e:
                last_err = e
                msg = str(e)
                if "isMobile" in msg or "setDefaultViewport" in msg or "not described in this scheme" in msg:
                    logger.warning(
                        f"Browser {index}: Camoufox new_context attempt {i + 1} failed (protocol): {msg[:180]}"
                    )
                    continue
                logger.warning(
                    f"Browser {index}: Camoufox new_context attempt {i + 1} failed: {msg[:180]}"
                )
                continue

        raise RuntimeError(
            f"Camoufox new_context failed (Playwright/Camoufox protocol mismatch): {last_err}"
        )

    async def _solve_captcha_in_page(self, page, index: int):
        """
        在已注入 widget 的页面里轮询 Turnstile token（与 _solve_turnstile 原有逻辑等价）。
        返回 token 字符串；解不出返回 None。驱动断开等致命错误直接上抛，由调用方处理 force_relaunch。
        """
        locator = page.locator('input[name="cf-turnstile-response"]')
        max_attempts = 30
        click_count = 0
        max_clicks = 10

        for attempt in range(max_attempts):
            try:
                try:
                    count = await locator.count()
                except Exception as e:
                    if self._is_driver_dead_error(e):
                        raise
                    if self.debug:
                        logger.debug(f"Browser {index}: Locator count failed on attempt {attempt + 1}: {str(e)}")
                    count = 0

                if count == 0:
                    if self.debug and attempt % 5 == 0:
                        logger.debug(f"Browser {index}: No token elements found on attempt {attempt + 1}")
                elif count == 1:
                    try:
                        token = await locator.input_value(timeout=500)
                        if token:
                            return token
                    except Exception as e:
                        if self._is_driver_dead_error(e):
                            raise
                        if self.debug:
                            logger.debug(f"Browser {index}: Single token element check failed: {str(e)}")
                else:
                    if self.debug:
                        logger.debug(f"Browser {index}: Found {count} token elements, checking all")

                    for i in range(count):
                        try:
                            element_token = await locator.nth(i).input_value(timeout=500)
                            if element_token:
                                return element_token
                        except Exception as e:
                            if self._is_driver_dead_error(e):
                                raise
                            if self.debug:
                                logger.debug(f"Browser {index}: Token element {i} check failed: {str(e)}")
                            continue

                if attempt > 2 and attempt % 3 == 0 and click_count < max_clicks:
                    click_success = await self._try_click_strategies(page, index)
                    click_count += 1
                    if click_success and self.debug:
                        logger.debug(f"Browser {index}: Click successful (click #{click_count}/{max_clicks})")
                    elif not click_success and self.debug:
                        logger.debug(f"Browser {index}: All click strategies failed on attempt {attempt + 1} (click #{click_count}/{max_clicks})")

                wait_time = min(0.5 + (attempt * 0.05), 2.0)
                await asyncio.sleep(wait_time)

                if self.debug and attempt % 5 == 0:
                    logger.debug(f"Browser {index}: Attempt {attempt + 1}/{max_attempts} - Waiting for token (clicks: {click_count}/{max_clicks})")

            except Exception as e:
                if self._is_driver_dead_error(e):
                    raise
                if self.debug:
                    logger.debug(f"Browser {index}: Attempt {attempt + 1} error: {str(e)}")
                continue

        return None

    async def _solve_turnstile(self, task_id: str, url: str, sitekey: str, action: Optional[str] = None, cdata: Optional[str] = None, req_proxy: Optional[str] = None):
        """Solve the Turnstile challenge."""
        proxy = None
        start_time = time.time()
        result_saved = False
        context = None
        force_relaunch = False

        index, browser, browser_config = await self.browser_pool.get()

        try:
            # Dead browsers must not stay out of the pool (thread=1 would soft-deadlock).
            if not self._is_browser_reusable(browser, index):
                logger.warning(f"Browser {index}: disconnected before solve, relaunching")
                browser, browser_config = await self._relaunch_browser(index, browser_config, old_browser=browser)

            # Never pass user_agent=None — it confuses some browser backends.
            context_options = {}
            if browser_config.get('useragent'):
                context_options["user_agent"] = browser_config['useragent']
            if (
                self.browser_type in ['chromium', 'chrome', 'msedge']
                and browser_config.get('sec_ch_ua')
                and str(browser_config['sec_ch_ua']).strip()
            ):
                context_options['extra_http_headers'] = {
                    'sec-ch-ua': browser_config['sec_ch_ua']
                }

            # per-request proxy 优先于全局 proxy_support
            if req_proxy and req_proxy.strip():
                proxy = req_proxy.strip()
                logger.info(f"Browser {index}: Using per-request proxy: {_mask_proxy(proxy)}")
            elif self.proxy_support:
                proxy_file_path = os.path.join(os.getcwd(), "proxies.txt")

                try:
                    with open(proxy_file_path) as proxy_file:
                        proxies = [line.strip() for line in proxy_file if line.strip()]

                    proxy = random.choice(proxies) if proxies else None

                    if proxy:
                        logger.info(f"Browser {index}: Selected proxy from file: {_mask_proxy(proxy)}")
                    else:
                        logger.info(f"Browser {index}: No proxies available in file")

                except FileNotFoundError:
                    logger.warning(f"Proxy file not found: {proxy_file_path}")
                    proxy = None
                except Exception as e:
                    logger.error(f"Error reading proxy file: {str(e)}")
                    proxy = None
            else:
                logger.info(f"Browser {index}: Solving without proxy (direct egress)")

            # 解析 proxy 格式并设置到 browser context
            if proxy:
                if '@' in proxy:
                    if '://' not in proxy:
                        raise ValueError(f"Invalid proxy format: {_mask_proxy(proxy)}")
                    scheme_part, auth_part = proxy.split('://', 1)
                    auth, address = auth_part.split('@', 1)
                    username, password = auth.split(':', 1)
                    ip, port = address.rsplit(':', 1)
                    context_options["proxy"] = {
                        "server": f"{scheme_part}://{ip}:{port}",
                        "username": username,
                        "password": password,
                    }
                    logger.info(
                        f"Browser {index}: Creating context with proxy {scheme_part}://{ip}:{port} (auth: {username}:***)"
                    )
                else:
                    parts = proxy.split(':')
                    if len(parts) == 5:
                        proxy_scheme, proxy_ip, proxy_port, proxy_user, proxy_pass = parts
                        context_options["proxy"] = {
                            "server": f"{proxy_scheme}://{proxy_ip}:{proxy_port}",
                            "username": proxy_user,
                            "password": proxy_pass,
                        }
                        logger.info(
                            f"Browser {index}: Creating context with proxy {proxy_scheme}://{proxy_ip}:{proxy_port} (auth: {proxy_user}:***)"
                        )
                    elif len(parts) == 3 and '://' in proxy:
                        context_options["proxy"] = {"server": proxy}
                        logger.info(f"Browser {index}: Creating context with proxy {_mask_proxy(proxy)}")
                    else:
                        raise ValueError(f"Invalid proxy format: {_mask_proxy(proxy)}")

            context = await self._create_browser_context(browser, context_options, index)
            page = await context.new_page()

            await self._antishadow_inject(page)

            await self._block_rendering(page)

            await page.add_init_script("""
        Object.defineProperty(navigator, 'webdriver', {
            get: () => undefined,
        });

        window.chrome = {
            runtime: {},
            loadTimes: function() {},
            csi: function() {},
        };
        """)

            if self.browser_type in ['chromium', 'chrome', 'msedge']:
                await page.set_viewport_size({"width": 500, "height": 100})
                if self.debug:
                    logger.debug(f"Browser {index}: Set viewport size to 500x100")

            if self.debug:
                logger.debug(f"Browser {index}: Starting Turnstile solve for URL: {url} with Sitekey: {sitekey} | Action: {action} | Cdata: {cdata} | Proxy: {_mask_proxy(proxy)}")
                logger.debug(f"Browser {index}: Setting up optimized page loading with resource blocking")

            if self.debug:
                logger.debug(f"Browser {index}: Loading real website directly: {url}")

            await page.goto(url, wait_until='domcontentloaded', timeout=30000)

            await self._unblock_rendering(page)

            # Inject Turnstile widget on the target site
            if self.debug:
                logger.debug(f"Browser {index}: Injecting Turnstile widget directly into target site")

            await self._inject_captcha_directly(page, sitekey, action or '', cdata or '', index)

            await asyncio.sleep(3)

            token = await self._solve_captcha_in_page(page, index)

            if token:
                elapsed_time = round(time.time() - start_time, 3)
                logger.success(f"Browser {index}: Successfully solved captcha - {COLORS.get('MAGENTA')}{token[:10]}{COLORS.get('RESET')} in {COLORS.get('GREEN')}{elapsed_time}{COLORS.get('RESET')} Seconds")
                await save_result(task_id, "turnstile", {"value": token, "elapsed_time": elapsed_time})
                result_saved = True
                return

            elapsed_time = round(time.time() - start_time, 3)
            await save_result(task_id, "turnstile", {"value": "CAPTCHA_FAIL", "elapsed_time": elapsed_time})
            result_saved = True
            if self.debug:
                logger.error(f"Browser {index}: Error solving Turnstile in {COLORS.get('RED')}{elapsed_time}{COLORS.get('RESET')} Seconds")
        except Exception as e:
            if self._is_driver_dead_error(e):
                force_relaunch = True
            if not result_saved:
                elapsed_time = round(time.time() - start_time, 3)
                try:
                    await save_result(task_id, "turnstile", {"value": "CAPTCHA_FAIL", "elapsed_time": elapsed_time})
                    result_saved = True
                except Exception as save_e:
                    logger.error(f"Failed to save failed task result for {task_id}: {save_e}")
            logger.error(f"Browser {index}: Error solving Turnstile: {str(e)}")
        finally:
            if self.debug:
                logger.debug(f"Browser {index}: Closing browser context and cleaning up")

            try:
                if context is not None:
                    await context.close()
                    if self.debug:
                        logger.debug(f"Browser {index}: Context closed successfully")
            except Exception as e:
                # context.close often fails AFTER the driver already died; treat as poison.
                if self._is_driver_dead_error(e):
                    force_relaunch = True
                if self.debug:
                    logger.warning(f"Browser {index}: Error closing context: {str(e)}")

            # Always put something back so the pool size never shrinks.
            try:
                still_ok = (not force_relaunch) and self._is_browser_reusable(browser, index)
                if still_ok:
                    await self.browser_pool.put((index, browser, browser_config))
                    if self.debug:
                        logger.debug(f"Browser {index}: Browser returned to pool")
                else:
                    try:
                        browser, browser_config = await self._relaunch_browser(
                            index, browser_config, old_browser=browser
                        )
                    except Exception as relaunch_err:
                        logger.error(
                            f"Browser {index}: relaunch failed, pool slot empty until restart: {relaunch_err}"
                        )
                        return
                    await self.browser_pool.put((index, browser, browser_config))
                    logger.warning(f"Browser {index}: replaced dead browser and returned to pool")
            except Exception as e:
                logger.warning(f"Browser {index}: Error returning browser to pool: {str(e)}")

    async def _execute_fetch_in_page(self, page, request_spec: dict, token: str, timeout_seconds: float):
        """
        在解题页面上下文里用 page.evaluate(fetch) 调上游 API（浏览器真实网络栈）。
        返回 {status, headers, body, body_type}。fetch 失败/超时/被 CORS 拦截时抛异常。
        """
        method = str(request_spec.get("method") or "POST").upper()
        headers = {str(k).lower(): v for k, v in (request_spec.get("headers") or {}).items()}
        body_type = str(request_spec.get("body_type") or "json").lower()
        token_field = str(request_spec.get("token_field") or "cf-turnstile-response")
        token_in = str(request_spec.get("token_in") or "body").lower()
        timeout_ms = max(1, min(int(timeout_seconds * 1000), 300000))

        return await page.evaluate(
            _EXECUTE_FETCH_JS,
            {
                "url": request_spec.get("url"),
                "method": method,
                "headers": headers,
                "body": request_spec.get("body"),
                "body_type": body_type,
                "token_field": token_field,
                "token_in": token_in,
                "token": token,
                "timeout_ms": timeout_ms,
            },
        )

    async def _solve_and_execute(self, task_id: str, url: str, sitekey: str, action: Optional[str] = None, cdata: Optional[str] = None, req_proxy: Optional[str] = None, request_spec: Optional[dict] = None, timeout_seconds: float = 30.0):
        """
        解 Turnstile 后不关 context，在同一个页面里用浏览器网络栈调上游 API，完成后释放浏览器。
        结果 dict 直接落库：成功带 token + api；解题失败 value=CAPTCHA_FAIL；fetch 失败 error_code=ERROR_EXECUTE_FAILED。
        """
        method = str((request_spec or {}).get("method") or "POST").upper()
        start_time = time.time()
        result_saved = False
        context = None
        force_relaunch = False
        final_result = None

        index, browser, browser_config = await self.browser_pool.get()

        try:
            # Dead browsers must not stay out of the pool (thread=1 would soft-deadlock).
            if not self._is_browser_reusable(browser, index):
                logger.warning(f"Browser {index}: disconnected before solve, relaunching")
                browser, browser_config = await self._relaunch_browser(index, browser_config, old_browser=browser)

            # Never pass user_agent=None — it confuses some browser backends.
            context_options = {}
            if browser_config.get('useragent'):
                context_options["user_agent"] = browser_config['useragent']
            if (
                self.browser_type in ['chromium', 'chrome', 'msedge']
                and browser_config.get('sec_ch_ua')
                and str(browser_config['sec_ch_ua']).strip()
            ):
                context_options['extra_http_headers'] = {
                    'sec-ch-ua': browser_config['sec_ch_ua']
                }

            # per-request proxy 优先于全局 proxy_support（与 _solve_turnstile 完全一致）
            proxy = None
            if req_proxy and req_proxy.strip():
                proxy = req_proxy.strip()
                logger.info(f"Browser {index}: Using per-request proxy: {_mask_proxy(proxy)}")
            elif self.proxy_support:
                proxy_file_path = os.path.join(os.getcwd(), "proxies.txt")
                try:
                    with open(proxy_file_path) as proxy_file:
                        proxies = [line.strip() for line in proxy_file if line.strip()]
                    proxy = random.choice(proxies) if proxies else None
                    if proxy:
                        logger.info(f"Browser {index}: Selected proxy from file: {_mask_proxy(proxy)}")
                    else:
                        logger.info(f"Browser {index}: No proxies available in file")
                except FileNotFoundError:
                    logger.warning(f"Proxy file not found: {proxy_file_path}")
                    proxy = None
                except Exception as e:
                    logger.error(f"Error reading proxy file: {str(e)}")
                    proxy = None
            else:
                logger.info(f"Browser {index}: Solving without proxy (direct egress)")

            # 解析 proxy 格式并设置到 browser context
            if proxy:
                if '@' in proxy:
                    if '://' not in proxy:
                        raise ValueError(f"Invalid proxy format: {_mask_proxy(proxy)}")
                    scheme_part, auth_part = proxy.split('://', 1)
                    auth, address = auth_part.split('@', 1)
                    username, password = auth.split(':', 1)
                    ip, port = address.rsplit(':', 1)
                    context_options["proxy"] = {
                        "server": f"{scheme_part}://{ip}:{port}",
                        "username": username,
                        "password": password,
                    }
                    logger.info(
                        f"Browser {index}: Creating context with proxy {scheme_part}://{ip}:{port} (auth: {username}:***)"
                    )
                else:
                    parts = proxy.split(':')
                    if len(parts) == 5:
                        proxy_scheme, proxy_ip, proxy_port, proxy_user, proxy_pass = parts
                        context_options["proxy"] = {
                            "server": f"{proxy_scheme}://{proxy_ip}:{proxy_port}",
                            "username": proxy_user,
                            "password": proxy_pass,
                        }
                        logger.info(
                            f"Browser {index}: Creating context with proxy {proxy_scheme}://{proxy_ip}:{proxy_port} (auth: {proxy_user}:***)"
                        )
                    elif len(parts) == 3 and '://' in proxy:
                        context_options["proxy"] = {"server": proxy}
                        logger.info(f"Browser {index}: Creating context with proxy {_mask_proxy(proxy)}")
                    else:
                        raise ValueError(f"Invalid proxy format: {_mask_proxy(proxy)}")

            context = await self._create_browser_context(browser, context_options, index)
            page = await context.new_page()

            await self._antishadow_inject(page)
            await self._block_rendering(page)
            await page.add_init_script("""
        Object.defineProperty(navigator, 'webdriver', {
            get: () => undefined,
        });

        window.chrome = {
            runtime: {},
            loadTimes: function() {},
            csi: function() {},
        };
        """)

            if self.browser_type in ['chromium', 'chrome', 'msedge']:
                await page.set_viewport_size({"width": 500, "height": 100})

            if self.debug:
                logger.debug(f"Browser {index}: Starting Turnstile solve for URL: {url} with Sitekey: {sitekey} | Action: {action} | Cdata: {cdata} | Proxy: {_mask_proxy(proxy)}")

            await page.goto(url, wait_until='domcontentloaded', timeout=30000)
            await self._unblock_rendering(page)

            await self._inject_captcha_directly(page, sitekey, action or '', cdata or '', index)
            await asyncio.sleep(3)

            token = await self._solve_captcha_in_page(page, index)

            if not token:
                elapsed_time = round(time.time() - start_time, 3)
                final_result = {
                    "status": "READY",
                    "value": "CAPTCHA_FAIL",
                    "createTime": int(time.time()),
                    "elapsed_time": elapsed_time,
                    "type": "execute",
                }
                await save_result(task_id, "execute", final_result)
                result_saved = True
                if self.debug:
                    logger.error(f"Browser {index}: execute task failed to solve Turnstile in {elapsed_time} Seconds")
                return final_result

            # token 已解出，不关 context，同一页面里调上游 API
            try:
                api_result = await self._execute_fetch_in_page(page, request_spec or {}, token, timeout_seconds)
            except Exception as e:
                elapsed_time = round(time.time() - start_time, 3)
                err_msg = str(e)[:300]
                target_url = (request_spec or {}).get("url", "")
                safe_url = target_url.split('?')[0]
                logger.error(f"Browser {index}: execute fetch failed {method} {safe_url}: {err_msg}")
                final_result = {
                    "status": "READY",
                    "value": token,
                    "createTime": int(time.time()),
                    "elapsed_time": elapsed_time,
                    "type": "execute",
                    "error_code": "ERROR_EXECUTE_FAILED",
                    "error_description": f"fetch failed: {err_msg}",
                }
                await save_result(task_id, "execute", final_result)
                result_saved = True
                return final_result

            elapsed_time = round(time.time() - start_time, 3)
            final_result = {
                "status": "READY",
                "value": token,
                "createTime": int(time.time()),
                "elapsed_time": elapsed_time,
                "type": "execute",
                "api": api_result,
            }
            await save_result(task_id, "execute", final_result)
            result_saved = True

            target_url = (request_spec or {}).get("url", "")
            safe_url = target_url.split('?')[0]
            logger.info(f"Browser {index}: execute {method} {safe_url} -> status={api_result.get('status')} elapsed={elapsed_time}s")

            return final_result

        except Exception as e:
            if self._is_driver_dead_error(e):
                force_relaunch = True
            if not result_saved:
                elapsed_time = round(time.time() - start_time, 3)
                final_result = {
                    "status": "READY",
                    "value": "CAPTCHA_FAIL",
                    "createTime": int(time.time()),
                    "elapsed_time": elapsed_time,
                    "type": "execute",
                }
                try:
                    await save_result(task_id, "execute", final_result)
                    result_saved = True
                except Exception as save_e:
                    logger.error(f"Failed to save failed task result for {task_id}: {save_e}")
            logger.error(f"Browser {index}: Error in execute task: {str(e)}")
            return final_result
        finally:
            if self.debug:
                logger.debug(f"Browser {index}: Closing browser context and cleaning up")

            try:
                if context is not None:
                    await context.close()
                    if self.debug:
                        logger.debug(f"Browser {index}: Context closed successfully")
            except Exception as e:
                # context.close often fails AFTER the driver already died; treat as poison.
                if self._is_driver_dead_error(e):
                    force_relaunch = True
                if self.debug:
                    logger.warning(f"Browser {index}: Error closing context: {str(e)}")

            # Always put something back so the pool size never shrinks.
            try:
                still_ok = (not force_relaunch) and self._is_browser_reusable(browser, index)
                if still_ok:
                    await self.browser_pool.put((index, browser, browser_config))
                    if self.debug:
                        logger.debug(f"Browser {index}: Browser returned to pool")
                else:
                    try:
                        browser, browser_config = await self._relaunch_browser(
                            index, browser_config, old_browser=browser
                        )
                    except Exception as relaunch_err:
                        logger.error(
                            f"Browser {index}: relaunch failed, pool slot empty until restart: {relaunch_err}"
                        )
                        return
                    await self.browser_pool.put((index, browser, browser_config))
                    logger.warning(f"Browser {index}: replaced dead browser and returned to pool")
            except Exception as e:
                logger.warning(f"Browser {index}: Error returning browser to pool: {str(e)}")






    async def process_turnstile(self):
        """Handle the /turnstile endpoint requests."""
        url = request.args.get('url')
        sitekey = request.args.get('sitekey')
        action = request.args.get('action')
        cdata = request.args.get('cdata')
        req_proxy = request.args.get('proxy')  # per-request proxy

        if not url or not sitekey:
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_WRONG_PAGEURL",
                "errorDescription": "Both 'url' and 'sitekey' are required"
            }), 200

        task_id = str(uuid.uuid4())
        await save_result(task_id, "turnstile", {
            "status": "CAPTCHA_NOT_READY",
            "createTime": int(time.time()),
            "url": url,
            "sitekey": sitekey,
            "action": action,
            "cdata": cdata
        })

        try:
            asyncio.create_task(self._solve_turnstile(task_id=task_id, url=url, sitekey=sitekey, action=action, cdata=cdata, req_proxy=req_proxy))

            if self.debug:
                logger.debug(f"Request completed with taskid {task_id}.")
            return jsonify({
                "errorId": 0,
                "taskId": task_id
            }), 200
        except Exception as e:
            logger.error(f"Unexpected error processing request: {str(e)}")
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_UNKNOWN",
                "errorDescription": str(e)
            }), 200

    async def process_execute(self):
        """Handle the POST /execute endpoint requests."""
        data = await request.get_json(silent=True)
        if not isinstance(data, dict):
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_WRONG_REQUEST",
                "errorDescription": "Invalid JSON body"
            }), 200

        url = data.get('url')
        sitekey = data.get('sitekey')
        action = data.get('action')
        cdata = data.get('cdata')
        req_proxy = data.get('proxy')

        if not url or not sitekey:
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_WRONG_PAGEURL",
                "errorDescription": "Both 'url' and 'sitekey' are required"
            }), 200

        request_spec = data.get('request')
        if not isinstance(request_spec, dict):
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_WRONG_REQUEST",
                "errorDescription": "request is required"
            }), 200

        # --- 校验 request spec（api-contract §4.2） ---
        target_url = request_spec.get('url')
        if not target_url or not isinstance(target_url, str) or not target_url.strip():
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_WRONG_REQUEST",
                "errorDescription": "request.url is required"
            }), 200
        if not re.match(r'^https?://', target_url, re.I):
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_WRONG_REQUEST",
                "errorDescription": "request.url must be an http(s) URL"
            }), 200

        method = str(request_spec.get('method') or 'POST').upper()
        if method not in ('GET', 'POST', 'PUT', 'PATCH', 'DELETE'):
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_WRONG_REQUEST",
                "errorDescription": f"Unsupported method: {method}"
            }), 200

        body_type = str(request_spec.get('body_type') or 'json').lower()
        if body_type not in ('json', 'form', 'text'):
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_WRONG_REQUEST",
                "errorDescription": f"Unsupported body_type: {body_type}"
            }), 200

        token_in = str(request_spec.get('token_in') or 'body').lower()
        if token_in not in ('body', 'header', 'query'):
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_WRONG_REQUEST",
                "errorDescription": f"Unsupported token_in: {token_in}"
            }), 200
        if token_in == 'body' and body_type == 'text':
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_WRONG_REQUEST",
                "errorDescription": "token_in=body requires body_type=json or form"
            }), 200
        if token_in == 'body' and method == 'GET':
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_WRONG_REQUEST",
                "errorDescription": "token_in=body is not valid for GET requests"
            }), 200

        headers = request_spec.get('headers')
        if headers is not None and not isinstance(headers, dict):
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_WRONG_REQUEST",
                "errorDescription": "request.headers must be an object"
            }), 200

        if not request_spec.get('token_field'):
            request_spec['token_field'] = 'cf-turnstile-response'

        try:
            timeout_seconds = float(data.get('timeout_seconds') or 30)
            if timeout_seconds <= 0:
                timeout_seconds = 30.0
        except (TypeError, ValueError):
            timeout_seconds = 30.0

        sync = bool(data.get('sync', False))

        task_id = str(uuid.uuid4())
        await save_result(task_id, "execute", {
            "status": "CAPTCHA_NOT_READY",
            "createTime": int(time.time()),
            "url": url,
            "sitekey": sitekey,
            "action": action,
            "cdata": cdata
        })

        try:
            task = asyncio.create_task(self._solve_and_execute(
                task_id=task_id, url=url, sitekey=sitekey, action=action, cdata=cdata,
                req_proxy=req_proxy, request_spec=request_spec, timeout_seconds=timeout_seconds,
            ))
        except Exception as e:
            logger.error(f"Unexpected error processing execute request: {str(e)}")
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_UNKNOWN",
                "errorDescription": str(e)
            }), 200

        if not sync:
            if self.debug:
                logger.debug(f"Execute request submitted with taskid {task_id}.")
            return jsonify({
                "errorId": 0,
                "taskId": task_id
            }), 200

        # 同步模式：阻塞到完成，直接返回 /result 的最终形态（附带 taskId 便于追踪）
        final_result = await task
        if not isinstance(final_result, dict):
            final_result = await load_result(task_id) or {}
        self._record_solve(task_id, self._result_is_success(final_result))
        resp, code = self._build_result_response(task_id, final_result)
        body = await resp.get_json()
        body["taskId"] = task_id
        return jsonify(body), code

    @staticmethod
    def _result_is_success(result) -> bool:
        """判断一个落库结果是否代表成功（供健康统计去重计数）。"""
        if not isinstance(result, dict):
            return False
        if result.get("error_code"):
            return False
        if result.get("value") == "CAPTCHA_FAIL":
            return False
        return bool(result.get("value"))

    @staticmethod
    def _build_result_response(task_id: str, result):
        """把落库的 turnstile/execute 结果 dict 转成 /result 响应（处理 error_code / api 字段）。"""
        if result == "CAPTCHA_NOT_READY" or (isinstance(result, dict) and result.get("status") == "CAPTCHA_NOT_READY"):
            return jsonify({"status": "processing"}), 200
        if isinstance(result, dict) and result.get("error_code"):
            return jsonify({
                "errorId": 1,
                "errorCode": result["error_code"],
                "errorDescription": result.get("error_description", "Execute failed")
            }), 200
        if isinstance(result, dict) and result.get("value") == "CAPTCHA_FAIL":
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_CAPTCHA_UNSOLVABLE",
                "errorDescription": "Workers could not solve the Captcha"
            }), 200
        if isinstance(result, dict) and result.get("value"):
            solution = {"token": result["value"]}
            if isinstance(result.get("api"), dict):
                solution["api"] = result["api"]
            return jsonify({
                "errorId": 0,
                "status": "ready",
                "solution": solution
            }), 200
        return jsonify({
            "errorId": 1,
            "errorCode": "ERROR_CAPTCHA_UNSOLVABLE",
            "errorDescription": "Workers could not solve the Captcha"
        }), 200

    async def get_result(self):
        """Return solved data"""
        task_id = request.args.get('id')

        if not task_id:
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_WRONG_CAPTCHA_ID",
                "errorDescription": "Invalid task ID/Request parameter"
            }), 200

        result = await load_result(task_id)
        if not result:
            return jsonify({
                "errorId": 1,
                "errorCode": "ERROR_CAPTCHA_UNSOLVABLE",
                "errorDescription": "Task not found"
            }), 200

        if result == "CAPTCHA_NOT_READY" or (isinstance(result, dict) and result.get("status") == "CAPTCHA_NOT_READY"):
            return jsonify({"status": "processing"}), 200

        self._record_solve(task_id, self._result_is_success(result))
        return self._build_result_response(task_id, result)

    

    @staticmethod
    async def health_check():
        """Health check endpoint for Docker healthcheck and external monitoring."""
        return jsonify({"status": "ok"}), 200

    async def health_stats(self):
        """详细健康度统计：累计 + 最近 100 个滑动窗口成功率。"""
        total = self.solve_stats["total"]
        succ = self.solve_stats["successes"]
        recent = self.solve_recent
        recent_succ = sum(1 for r in recent if r)
        return jsonify({
            "total": total,
            "successes": succ,
            "failures": self.solve_stats["failures"],
            "success_rate": (succ / total) if total > 0 else 0.0,
            "recent_window_size": len(recent),
            "recent_success_rate": (recent_succ / len(recent)) if recent else 0.0,
        }), 200

    def _record_solve(self, task_id, success):
        """记录一次求解结果（按 task_id 去重）。"""
        if task_id in self.solve_counted:
            return
        # 集合到达上限时只保留当前 task_id（避免 clear 后立刻重复计数）
        if len(self.solve_counted) > 5000:
            self.solve_counted = {task_id}
        else:
            self.solve_counted.add(task_id)
        self.solve_stats["total"] += 1
        if success:
            self.solve_stats["successes"] += 1
        else:
            self.solve_stats["failures"] += 1
        self.solve_recent.append(success)
        if len(self.solve_recent) > 100:
            self.solve_recent = self.solve_recent[-100:]

    @staticmethod
    async def index():
        """Serve the API documentation page."""
        return """
            <!DOCTYPE html>
            <html lang="zh-CN">
            <head>
                <meta charset="UTF-8">
                <meta name="viewport" content="width=device-width, initial-scale=1.0">
                <title>JoveMage Turnstile Solver API</title>
            </head>
            <body style="background:#111827;color:#e5e7eb;font-family:system-ui,sans-serif;min-height:100vh;display:flex;align-items:center;justify-content:center">
                <div style="background:#1f2937;padding:32px;border-radius:12px;max-width:680px;width:100%;border:1px solid #ef4444">
                    <h1 style="color:#ef4444">JoveMage Turnstile Solver API</h1>
                    <p>提交求解任务（返回 <code>taskId</code>）：</p>
                    <ul>
                        <li><code>url</code>: Turnstile 所在真实页面 URL（必填）</li>
                        <li><code>sitekey</code>: Cloudflare Turnstile sitekey（必填）</li>
                        <li><code>action</code> / <code>cdata</code> / <code>proxy</code>: 可选</li>
                    </ul>
                    <p>轮询结果：<code>GET /result?id=&lt;taskId&gt;</code></p>
                    <p>浏览器会话内执行：<code>POST /execute</code>（解 Turnstile 后在同一页面调上游 API，token 自动注入）</p>
                    <p>健康检查：<code>GET /health</code> / <code>GET /health/stats</code></p>
                </div>
            </body>
            </html>
        """


def parse_args():
    """Parse command-line arguments."""
    parser = argparse.ArgumentParser(description="Turnstile API Server")

    parser.add_argument('--no-headless', action='store_true', help='Run the browser with GUI (disable headless mode). By default, headless mode is enabled.')
    parser.add_argument('--useragent', type=str, help='User-Agent string (if not specified, random configuration is used)')
    parser.add_argument('--debug', action='store_true', help='Enable or disable debug mode for additional logging and troubleshooting information (default: False)')
    parser.add_argument('--browser_type', type=str, default='chromium', help='Specify the browser type for the solver. Supported options: chromium, chrome, msedge, camoufox (default: chromium)')
    parser.add_argument('--thread', type=int, default=4, help='Set the number of browser threads to use for multi-threaded mode. Increasing this will speed up execution but requires more resources (default: 4)')
    parser.add_argument('--proxy', action='store_true', help='Enable proxy support for the solver (Default: False)')
    parser.add_argument('--random', action='store_true', help='Use random User-Agent and Sec-CH-UA configuration from pool')
    parser.add_argument('--browser', type=str, help='Specify browser name to use (e.g., chrome, firefox)')
    parser.add_argument('--version', type=str, help='Specify browser version to use (e.g., 139, 141)')
    parser.add_argument('--host', type=str, default='0.0.0.0', help='Specify the IP address where the API solver runs. (Default: 127.0.0.1)')
    parser.add_argument('--port', type=str, default='5072', help='Set the port for the API solver to listen on. (Default: 5072)')
    return parser.parse_args()


def create_app(headless: bool, useragent: str, debug: bool, browser_type: str, thread: int, proxy_support: bool, use_random_config: bool, browser_name: str, browser_version: str) -> Quart:
    server = TurnstileAPIServer(headless=headless, useragent=useragent, debug=debug, browser_type=browser_type, thread=thread, proxy_support=proxy_support, use_random_config=use_random_config, browser_name=browser_name, browser_version=browser_version)
    return server.app


if __name__ == '__main__':
    args = parse_args()
    browser_types = [
        'chromium',
        'chrome',
        'msedge',
        'camoufox',
    ]
    if args.browser_type not in browser_types:
        logger.error(f"Unknown browser type: {COLORS.get('RED')}{args.browser_type}{COLORS.get('RESET')} Available browser types: {browser_types}")
    else:
        app = create_app(
            headless=not args.no_headless, 
            debug=args.debug, 
            useragent=args.useragent, 
            browser_type=args.browser_type, 
            thread=args.thread, 
            proxy_support=args.proxy,
            use_random_config=args.random,
            browser_name=args.browser,
            browser_version=args.version
        )
        app.run(host=args.host, port=int(args.port))
