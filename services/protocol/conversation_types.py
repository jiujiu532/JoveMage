from __future__ import annotations

"""Shared conversation protocol types.

Split out of conversation.py so Firefly orchestration (and future channel
modules) can import request/output/error types without circular imports.
"""

import time
from dataclasses import dataclass, field
from typing import Any


def _public_image_error_message(message: str, code: str | None = None) -> str:
    """Lazy bridge to conversation.public_image_error_message (avoids cycle)."""
    from services.protocol.conversation import public_image_error_message

    return public_image_error_message(message, code=code)


class ImageGenerationError(Exception):
    def __init__(
        self,
        message: str,
        status_code: int = 502,
        error_type: str = "server_error",
        code: str | None = "upstream_error",
        param: str | None = None,
        account_email: str = "",
        conversation_id: str = "",
        raw_error: str = "",
        upstream_error: str = "",
        raw_upstream_message: str = "",
    ) -> None:
        super().__init__(message)
        self.status_code = status_code
        self.error_type = error_type
        self.code = code
        self.param = param
        self.account_email = account_email
        self.conversation_id = conversation_id
        self.raw_error = raw_error
        self.upstream_error = upstream_error
        self.raw_upstream_message = raw_upstream_message

    def to_openai_error(self) -> dict[str, Any]:
        error_dict = {
            "error": {
                "message": _public_image_error_message(str(self), code=self.code),
                "type": self.error_type,
                "param": self.param,
                "code": self.code,
            }
        }
        if self.account_email:
            error_dict["error"]["account_email"] = self.account_email
        return error_dict


@dataclass
class ConversationRequest:
    model: str = "auto"
    prompt: str = ""
    messages: list[dict[str, Any]] | None = None
    thinking_effort: str = ""
    images: list[str] | None = None
    n: int = 1
    size: str | None = None
    quality: str = "auto"
    # 旁路渠道显式分辨率（如 vivify 1K/2K/4K）；OpenAI 兼容字段外可选扩展
    resolution: str | None = None
    response_format: str = "b64_json"
    base_url: str | None = None
    message_as_error: bool = False
    progress_callback: Any = None  # Callable[[str], None] | None
    call_id: str = ""
    # 与 LoggedCall.trace_id 对齐的全链路溯源键（由 body._trace_id 注入）
    trace_id: str = ""
    trace_image_perf: bool = False


@dataclass
class ImageOutput:
    kind: str
    model: str
    index: int
    total: int
    created: int = field(default_factory=lambda: int(time.time()))
    text: str = ""
    upstream_event_type: str = ""
    data: list[dict[str, Any]] = field(default_factory=list)
    account_email: str = ""
    conversation_id: str = ""

    def to_chunk(self) -> dict[str, Any]:
        chunk: dict[str, Any] = {
            "object": "image.generation.chunk",
            "created": self.created,
            "model": self.model,
            "index": self.index,
            "total": self.total,
            "progress_text": self.text,
            "upstream_event_type": self.upstream_event_type,
            "data": [],
        }
        if self.account_email:
            chunk["_account_email"] = self.account_email
        if self.conversation_id:
            chunk["_conversation_id"] = self.conversation_id
        if self.kind == "message":
            chunk.update({
                "object": "image.generation.message",
                "message": self.text,
            })
            chunk.pop("progress_text", None)
            chunk.pop("upstream_event_type", None)
        elif self.kind == "result":
            chunk.update({
                "object": "image.generation.result",
                "data": self.data,
            })
            chunk.pop("progress_text", None)
            chunk.pop("upstream_event_type", None)
        return chunk

