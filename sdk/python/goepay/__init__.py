"""GoePay 商户接入 SDK（兼容易支付协议的 V1 MD5 / V2 RSA 接口）。

只依赖标准库；V2 接口的 RSA 签名与验签需要另外安装 cryptography。
"""

from .client import NOTIFY_SUCCESS, Client
from .errors import ApiError, GoePayError, ResponseError, SignatureError
from .sign import (
    load_private_key,
    load_public_key,
    md5_sign,
    md5_verify,
    params_from_query,
    parse_response,
    rsa_sign,
    rsa_verify,
    sign_content,
    verify_response,
)

__all__ = [
    "Client",
    "NOTIFY_SUCCESS",
    "GoePayError",
    "ApiError",
    "ResponseError",
    "SignatureError",
    "sign_content",
    "md5_sign",
    "md5_verify",
    "rsa_sign",
    "rsa_verify",
    "load_private_key",
    "load_public_key",
    "params_from_query",
    "parse_response",
    "verify_response",
]
__version__ = "0.1.0"
