"""SDK 的错误类型。"""

from typing import Any, Dict, Optional


class GoePayError(Exception):
    """SDK 抛出的全部错误的基类（配置错误、参数错误也直接用它）。"""


class ApiError(GoePayError):
    """平台明确返回了失败：code 不是成功码。msg 可直接展示，但不要拿它的文字做程序判断。"""

    def __init__(self, code: int, msg: str, http_status: int, retry_after: Optional[int], response: Dict[str, Any]):
        super().__init__("GoePay 接口返回失败（code=%d）：%s" % (code, msg))
        self.code = code  # 协议错误码（负数）
        self.msg = msg  # 平台返回的提示
        self.http_status = http_status  # HTTP 状态码（限速时为 429）
        self.retry_after = retry_after  # 响应头 Retry-After 的秒数，没有则为 None
        self.response = response  # 完整的响应


class ResponseError(GoePayError):
    """响应不是预期的 JSON（网关错误页、被截断等）。结果未知：下单、退款、转账请用原单号重试或查询。"""

    def __init__(self, message: str, http_status: int, body: str):
        super().__init__(message)
        self.http_status = http_status
        self.body = body  # 响应体开头的一小段，便于排查


class SignatureError(GoePayError):
    """平台响应的签名校验失败（或时间戳超出允许范围）。不要信任这份响应。"""
