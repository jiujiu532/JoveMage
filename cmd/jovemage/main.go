package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/jiujiu532/jovemage/internal/app"
	"github.com/jiujiu532/jovemage/internal/version"
)

func main() {
	configPath := flag.String("config", "", "config.json 路径；默认读取 CHATGPT2API_CONFIG 或仓库根 config.json")
	dataDir := flag.String("data-dir", "data", "运行数据目录；默认 data")
	ownerDir := flag.String("owner-dir", "", "Go owner 状态目录；为空时使用 <data-dir>/go_migrate/owners")
	stopProofDir := flag.String("stop-proof-dir", "", "跨进程停止证明 marker 目录；为空时使用 <data-dir>/go_migrate/python_stopped")
	leaseTTLSeconds := flag.Int64("lease-ttl-seconds", 0, "Go owner 写权租约有效时长（秒）；0 时回退配置/默认 5 分钟")
	listen := flag.String("listen", "", "监听地址，默认 127.0.0.1:8000")
	webRoot := flag.String("web-root", defaultWebRoot(), "静态资源目录；空则不挂载")
	versionPath := flag.String("version-file", "VERSION", "VERSION 文件路径；相对裸文件名按可执行文件目录解析")
	flag.Parse()

	if err := app.Run(app.Options{
		ConfigPath:   *configPath,
		DataDir:      *dataDir,
		OwnerDir:     *ownerDir,
		StopProofDir: *stopProofDir,
		LeaseTTL:     time.Duration(*leaseTTLSeconds) * time.Second,
		VersionPath:  version.Resolve(*versionPath),
		Listen:       *listen,
		WebRoot:      *webRoot,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "jovemage: %v\n", err)
		os.Exit(1)
	}
}

func defaultWebRoot() string {
	for _, candidate := range []string{"web_dist", "web-vue/dist"} {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
	}
	return ""
}
