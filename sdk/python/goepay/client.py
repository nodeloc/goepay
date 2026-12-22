"""GoePay 商户接口客户端。"""

import re
import time
import urllib.error
import urllib.request
from typing import Any, Dict, Mapping, Optional
from urllib.parse import urlencode

from .errors import ApiError, GoePayError, ResponseError, SignatureError
from .sign import load_private_key, load_public_key, md5_sign, md5_verify, parse_response, rsa_sign, rsa_verify

#: 通知处理成功后应当原样输出的响应体。
NOTIFY_SUCCESS = "success"

# 金额：元，字符串，最多两位小数。SDK 不做任何金额运算，只检查格式。
_MONEY_RE = re.compile(r"[0-9]+(\.[0-9]{1,2})?")
_MAX_RESPONSE = 4 << 20


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    """不跟随重定向：凭据不会被带到别的地址。"""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class Client:
    """GoePay 商户接口客户端。

    方法的参数与返回值都使用协议里的字段名（out_trade_no、notify_url……），SDK 负责补上
    pid、timestamp、sign、sign_type，并在 V2 接口成功时用平台公钥校验响应签名。
    金额一律传字符串（例如 ``"1.00"``），传 float 会被拒绝。

    :param base_url: 接口根地址，例如 ``https://pay.example.com/``
    :param pid: 商户 ID
    :param key: 商户 MD5 密钥（V1 接口、V1 通知验签）
    :param private_key: 商户 RSA 私钥：Base64(PKCS#8 DER) 或 PEM（V2 接口）
    :param platform_public_key: 平台公钥：Base64(X.509 DER) 或 PEM（V2 响应与通知验签）
    :param timeout: 单次请求的超时（秒），默认 10
    :param response_max_skew: V2 响应时间戳允许的最大偏差（秒），默认 300；0 表示不检查
    """

    def __init__(
        self,
        base_url: str,
        pid: Any,
        key: Optional[str] = None,
        private_key: Optional[str] = None,
        platform_public_key: Optional[str] = None,
        timeout: float = 10.0,
        response_max_skew: int = 300,
    ):
        if not isinstance(base_url, str) or not re.match(r"https?://", base_url, re.I):
            raise GoePayError("base_url 必须是 http(s):// 开头的接口根地址")
        self.base_url = base_url if base_url.endswith("/") else base_url + "/"
        self.pid = str(pid)
        if not re.fullmatch(r"[0-9]+", self.pid):
            raise GoePayError("pid 必须是数字形式的商户 ID")
        self.timeout = timeout
        self.response_max_skew = response_max_skew
        self.__key = key or ""
        # 密钥在构造时解析：格式不对立刻报错，而不是等到第一笔通知进来
        self.__private_key = load_private_key(private_key) if private_key else None
        self.__platform_public_key = load_public_key(platform_public_key) if platform_public_key else None
        self.__opener = urllib.request.build_opener(_NoRedirect)

    def __repr__(self) -> str:
        # 不输出任何密钥
        return "goepay.Client(base_url=%r, pid=%r)" % (self.base_url, self.pid)

    # ------------------------------------------------------------ 参数与签名

    @staticmethod
    def _clean(params: Optional[Mapping[str, Any]]) -> Dict[str, str]:
        out: Dict[str, str] = {}
        for key, value in (params or {}).items():
            if value is None or key in ("sign", "sign_type"):
                continue
            if key == "money":
                if not isinstance(value, str) or not _MONEY_RE.fullmatch(value):
                    raise GoePayError('金额(money)必须是字符串，单位元，最多两位小数，例如 "1.00"')
                out[key] = value
            elif isinstance(value, str):
                out[key] = value
            elif isinstance(value, int) and not isinstance(value, bool):
                out[key] = str(value)
            else:
                raise GoePayError("参数 %s 必须是字符串或整数" % key)
        return out

    def _sign_v1(self, params: Optional[Mapping[str, Any]]) -> Dict[str, str]:
        if not self.__key:
            raise GoePayError("V1 接口需要商户密钥（key）")
        p = self._clean(params)
        p["pid"] = self.pid
        p["sign"] = md5_sign(p, self.__key)
        p["sign_type"] = "MD5"
        return p

    def _sign_v2(self, params: Optional[Mapping[str, Any]]) -> Dict[str, str]:
        if self.__private_key is None:
            raise GoePayError("V2 接口需要商户 RSA 私钥（private_key）")
        p = self._clean(params)
        p["pid"] = self.pid
        p["timestamp"] = str(int(time.time()))
        p["sign"] = rsa_sign(p, self.__private_key)
        p["sign_type"] = "RSA"
        return p

    # ------------------------------------------------------------ HTTP

    def _post(self, path: str, form: Mapping[str, str], ok_code: int, signed: bool) -> Dict[str, Any]:
        request = urllib.request.Request(
            self.base_url + path,
            data=urlencode(form).encode("ascii"),
            headers={"Content-Type": "application/x-www-form-urlencoded", "Accept": "application/json"},
            method="POST",
        )
        try:
            with self.__opener.open(request, timeout=self.timeout) as response:
                status, headers, raw = response.status, response.headers, response.read(_MAX_RESPONSE)
        except urllib.error.HTTPError as err:  # 4xx / 5xx / 未跟随的 3xx：响应体里可能仍是协议形状的 JSON
            status, headers, raw = err.code, err.headers, err.read(_MAX_RESPONSE)
        text = raw.decode("utf-8", errors="replace")
        try:
            data, sign_params = parse_response(text)
        except ValueError:
            raise ResponseError("GoePay 返回了无法解析的响应（HTTP %d）" % status, status, text[:200]) from None
        code = data.get("code")
        if not isinstance(code, int) or isinstance(code, bool):
            raise ResponseError("GoePay 的响应缺少 code（HTTP %d）" % status, status, text[:200])
        if code != ok_code or not 200 <= status <= 299:
            retry_after = headers.get("Retry-After") if headers is not None else None
            msg = data.get("msg")
            raise ApiError(
                code,
                msg if isinstance(msg, str) else "",
                status,
                int(retry_after) if retry_after and retry_after.isdigit() else None,
                data,
            )
        if signed:
            self._verify_response(sign_params)
        return data

    def _verify_response(self, sign_params: Mapping[str, str]) -> None:
        if sign_params.get("sign_type") != "RSA" or not rsa_verify(sign_params, self.__platform_public_key):
            raise SignatureError("平台响应验签失败")
        if self.response_max_skew > 0:
            ts = sign_params.get("timestamp", "")
            if not re.fullmatch(r"[0-9]{1,12}", ts) or abs(time.time() - int(ts)) > self.response_max_skew:
                raise SignatureError("平台响应的时间戳超出允许范围")

    def _v2(self, path: str, params: Optional[Mapping[str, Any]]) -> Dict[str, Any]:
        if self.__platform_public_key is None:
            raise GoePayError("V2 接口需要平台公钥（platform_public_key）来校验响应")
        return self._post(path, self._sign_v2(params), 0, True)

    def _v1_api(self, act: str, params: Optional[Mapping[str, Any]], ok_code: int = 1) -> Dict[str, Any]:
        if not self.__key:
            raise GoePayError("V1 接口需要商户密钥（key）")
        form = self._clean(params)
        # 密钥放在请求体里，不出现在地址（访问日志）中
        form["pid"], form["key"] = self.pid, self.__key
        return self._post("api.php?act=" + act, form, ok_code, False)

    # ------------------------------------------------------------ V1（MD5）

    @property
    def v1_submit_endpoint(self) -> str:
        """V1 页面跳转支付的提交地址。"""
        return self.base_url + "submit.php"

    def v1_submit_params(self, order: Mapping[str, Any]) -> Dict[str, str]:
        """页面跳转支付的表单参数（已签名）。把它们作为隐藏字段 POST 到 v1_submit_endpoint。"""
        return self._sign_v1(order)

    def v1_submit_url(self, order: Mapping[str, Any]) -> str:
        """页面跳转支付的完整地址（GET 跳转用）。"""
        return self.v1_submit_endpoint + "?" + urlencode(self._sign_v1(order))

    def v1_create(self, order: Mapping[str, Any]) -> Dict[str, Any]:
        """API 下单（mapi.php）。返回 trade_no 以及 payurl / qrcode / urlscheme 三者之一。"""
        return self._post("mapi.php", self._sign_v1(order), 1, False)

    def v1_merchant_info(self) -> Dict[str, Any]:
        """查询商户信息（api.php?act=query）。"""
        return self._v1_api("query", None)

    def v1_settlements(self, params: Optional[Mapping[str, Any]] = None) -> Dict[str, Any]:
        """查询结算记录（act=settle）。可选 limit、page 或 offset。没有记录时平台返回失败码。"""
        return self._v1_api("settle", params)

    def v1_query_order(self, params: Mapping[str, Any]) -> Dict[str, Any]:
        """查询单个订单（act=order）。传 trade_no 或 out_trade_no。"""
        return self._v1_api("order", params)

    def v1_orders(self, params: Optional[Mapping[str, Any]] = None) -> Dict[str, Any]:
        """批量查询订单（act=orders）。可选 limit（最大 50）、page。"""
        return self._v1_api("orders", params)

    def v1_refund(self, params: Mapping[str, Any]) -> Dict[str, Any]:
        """订单退款（act=refund）。传 trade_no 或 out_trade_no，以及 money。

        这个接口的成功码是 0，SDK 已处理。它没有退款单号，不能安全重试。
        """
        return self._v1_api("refund", params, 0)

    # ------------------------------------------------------------ V2（RSA）

    @property
    def submit_endpoint(self) -> str:
        """V2 页面跳转支付的提交地址。"""
        return self.base_url + "api/pay/submit"

    def submit_params(self, order: Mapping[str, Any]) -> Dict[str, str]:
        """页面跳转支付的表单参数（已签名，含 timestamp；请在生成后 5 分钟内提交）。"""
        return self._sign_v2(order)

    def submit_url(self, order: Mapping[str, Any]) -> str:
        """页面跳转支付的完整地址（GET 跳转用）。"""
        return self.submit_endpoint + "?" + urlencode(self._sign_v2(order))

    def create(self, order: Mapping[str, Any]) -> Dict[str, Any]:
        """统一下单。返回 trade_no、pay_type、pay_info。"""
        return self._v2("api/pay/create", order)

    def query(self, params: Mapping[str, Any]) -> Dict[str, Any]:
        """订单查询。传 trade_no 或 out_trade_no。"""
        return self._v2("api/pay/query", params)

    def refund(self, params: Mapping[str, Any]) -> Dict[str, Any]:
        """订单退款。传 trade_no 或 out_trade_no、money，建议带 out_refund_no（幂等键）。"""
        return self._v2("api/pay/refund", params)

    def refund_query(self, params: Mapping[str, Any]) -> Dict[str, Any]:
        """退款查询。传 refund_no 或 out_refund_no。status 为 1 才是退款成功。"""
        return self._v2("api/pay/refundquery", params)

    def close(self, params: Mapping[str, Any]) -> Dict[str, Any]:
        """关闭未支付的订单。传 trade_no 或 out_trade_no。"""
        return self._v2("api/pay/close", params)

    def merchant_info(self) -> Dict[str, Any]:
        """查询商户信息。"""
        return self._v2("api/merchant/info", None)

    def merchant_orders(self, params: Optional[Mapping[str, Any]] = None) -> Dict[str, Any]:
        """查询订单列表。可选 offset、limit（最大 50）、status。"""
        return self._v2("api/merchant/orders", params)

    def transfer_submit(self, params: Mapping[str, Any]) -> Dict[str, Any]:
        """发起代付。type、account、money 必填，建议带 out_biz_no（幂等键）。status 为 0 表示处理中，不是失败。"""
        return self._v2("api/transfer/submit", params)

    def transfer_query(self, params: Mapping[str, Any]) -> Dict[str, Any]:
        """查询代付。传 biz_no 或 out_biz_no。"""
        return self._v2("api/transfer/query", params)

    def transfer_balance(self) -> Dict[str, Any]:
        """查询可用于代付的余额。"""
        return self._v2("api/transfer/balance", None)

    # ------------------------------------------------------------ 通知

    def verify_notify(self, params: Mapping[str, Any]) -> bool:
        """校验支付结果通知（异步通知与同步跳转通用）。

        传入收到的**全部**查询参数。按 sign_type 选择算法：RSA 用平台公钥，MD5 用商户密钥；
        没有配置对应密钥、sign_type 不认识、签名不对都返回 False，不会抛出异常。
        验签通过后仍需判断 ``trade_status == "TRADE_SUCCESS"`` 并核对订单金额。
        """
        if not isinstance(params, Mapping):
            return False
        # 平台的 RSA 密钥由所有商户共用：别的商户收到的真实通知签名同样有效，必须核对 pid
        if str(params.get("pid", "")) != self.pid:
            return False
        sign_type = params.get("sign_type")
        if sign_type == "RSA":
            return self.__platform_public_key is not None and rsa_verify(params, self.__platform_public_key)
        if sign_type == "MD5":
            return bool(self.__key) and md5_verify(params, self.__key)
        return False
