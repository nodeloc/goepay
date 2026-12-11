"""签名与验签。

规则（V1、V2 共用）：

1. 去掉 sign、sign_type、值为空字符串的参数、数组型参数（键名带 ``[`` 或值不是标量）；
2. 按键名的字节序升序；
3. 以 ``k=v`` 用 ``&`` 连接，值保持原样，不做 URL 编码。

V1：md5(待签名串 + 商户密钥) 的小写十六进制。
V2：SHA256withRSA（PKCS#1 v1.5），标准 Base64；需要安装 cryptography。
"""

import base64
import binascii
import hashlib
import hmac
import json
from typing import Any, Dict, Mapping, Optional, Tuple
from urllib.parse import parse_qsl

from .errors import GoePayError


def _scalar(value: Any) -> Optional[str]:
    """把一个参数值转成参与签名的文本；不参与签名的返回 None。"""
    if isinstance(value, str):
        return value
    if isinstance(value, int) and not isinstance(value, bool):
        return str(value)
    return None


def sign_content(params: Mapping[str, Any]) -> str:
    """生成待签名串。params 的值应为字符串或整数。"""
    items = []
    for key, value in params.items():
        if key in ("sign", "sign_type") or "[" in key:
            continue
        text = _scalar(value)
        if text is None or text == "":
            continue
        items.append((key, text))
    # Python 按码点比较字符串，与 UTF-8 的字节序一致
    items.sort(key=lambda kv: kv[0])
    return "&".join("%s=%s" % kv for kv in items)


def md5_sign(params: Mapping[str, Any], key: str) -> str:
    """V1 签名。"""
    if not isinstance(key, str) or key == "":
        raise GoePayError("未提供商户密钥（key）")
    return hashlib.md5((sign_content(params) + key).encode("utf-8")).hexdigest()


def md5_verify(params: Mapping[str, Any], key: str) -> bool:
    """校验 V1 签名（常数时间比较）。签名取自 params["sign"]，协议约定为 32 位小写十六进制。"""
    got = params.get("sign")
    if not isinstance(got, str) or len(got) != 32 or not isinstance(key, str) or key == "":
        return False
    return hmac.compare_digest(md5_sign(params, key).encode("utf-8"), got.encode("utf-8"))


def _crypto():
    try:
        from cryptography.exceptions import InvalidSignature
        from cryptography.hazmat.primitives import hashes, serialization
        from cryptography.hazmat.primitives.asymmetric import padding, rsa
    except ImportError:
        raise GoePayError("RSA 签名与验签需要 cryptography 库，请先安装：pip install cryptography") from None
    return InvalidSignature, hashes, serialization, padding, rsa


def load_private_key(key: Any):
    """解析商户 RSA 私钥：Base64 编码的 PKCS#8 DER（商户中心给出的格式），或完整的 PEM。"""
    _, _, serialization, _, rsa = _crypto()
    if isinstance(key, rsa.RSAPrivateKey):
        return key
    if not isinstance(key, str) or key.strip() == "":
        raise GoePayError("未提供商户 RSA 私钥（private_key）")
    try:
        text = key.strip()
        if "-----BEGIN" in text:
            obj = serialization.load_pem_private_key(text.encode("ascii"), password=None)
        else:
            obj = serialization.load_der_private_key(base64.b64decode("".join(text.split()), validate=True), password=None)
    except Exception:
        obj = None  # 不带上原始错误：其中可能包含密钥内容
    if not isinstance(obj, rsa.RSAPrivateKey):
        raise GoePayError("商户 RSA 私钥格式不正确：需要 Base64 编码的 PKCS#8 DER 或 PEM")
    return obj


def load_public_key(key: Any):
    """解析平台公钥：Base64 编码的 X.509（SubjectPublicKeyInfo）DER，或完整的 PEM。"""
    _, _, serialization, _, rsa = _crypto()
    if isinstance(key, rsa.RSAPublicKey):
        return key
    if not isinstance(key, str) or key.strip() == "":
        raise GoePayError("未提供平台公钥（platform_public_key）")
    try:
        text = key.strip()
        if "-----BEGIN" in text:
            obj = serialization.load_pem_public_key(text.encode("ascii"))
        else:
            obj = serialization.load_der_public_key(base64.b64decode("".join(text.split()), validate=True))
    except Exception:
        obj = None
    if not isinstance(obj, rsa.RSAPublicKey):
        raise GoePayError("平台公钥格式不正确：需要 Base64 编码的 X.509 DER 或 PEM")
    return obj


def rsa_sign(params: Mapping[str, Any], private_key: Any) -> str:
    """V2 签名：用商户私钥对待签名串做 SHA256withRSA，返回 Base64。"""
    _, hashes, _, padding, _ = _crypto()
    key = load_private_key(private_key)
    signature = key.sign(sign_content(params).encode("utf-8"), padding.PKCS1v15(), hashes.SHA256())
    return base64.b64encode(signature).decode("ascii")


def rsa_verify(params: Mapping[str, Any], platform_public_key: Any) -> bool:
    """用平台公钥校验平台的通知或响应。签名取自 params["sign"]。"""
    invalid_signature, hashes, _, padding, _ = _crypto()
    key = load_public_key(platform_public_key)
    sig = params.get("sign")
    if not isinstance(sig, str) or sig.strip() == "":
        return False
    try:
        # 经 URL 传递时 Base64 里的 + 可能被还原成空格
        raw = base64.b64decode(sig.strip().replace(" ", "+"), validate=True)
    except (binascii.Error, ValueError):
        return False
    try:
        key.verify(raw, sign_content(params).encode("utf-8"), padding.PKCS1v15(), hashes.SHA256())
    except invalid_signature:
        return False
    return True


def params_from_query(query: str) -> Dict[str, str]:
    """把查询串转成参数表：同名参数取最后一个。处理通知时传入请求地址里 ? 之后的部分。"""
    if query.startswith("?"):
        query = query[1:]
    return dict(parse_qsl(query, keep_blank_values=True, encoding="utf-8", errors="replace"))


def parse_response(body: str) -> Tuple[Dict[str, Any], Dict[str, str]]:
    """解析接口返回的 JSON，并取出参与签名的字段。

    返回 (data, sign_params)：sign_params 只含顶层的字符串与数字（数字取 JSON 里的原文），
    null、数组、对象、布尔不参与。响应不是 JSON 对象时抛 ValueError。
    """
    data = json.loads(body)
    if not isinstance(data, dict):
        raise ValueError("响应不是 JSON 对象")
    literal = json.loads(body, parse_int=str, parse_float=str)
    sign_params: Dict[str, str] = {}
    for key, value in data.items():
        if isinstance(value, str):
            sign_params[key] = value
        elif isinstance(value, (int, float)) and not isinstance(value, bool):
            sign_params[key] = literal[key]
    return data, sign_params


def verify_response(body: str, platform_public_key: Any) -> bool:
    """校验一份 V2 成功响应的平台签名。"""
    try:
        _, sign_params = parse_response(body)
    except ValueError:
        return False
    if sign_params.get("sign_type") != "RSA":
        return False
    return rsa_verify(sign_params, platform_public_key)
