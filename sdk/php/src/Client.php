<?php

declare(strict_types=1);

namespace GoePay;

/**
 * GoePay 商户接口客户端。
 *
 * 方法的参数与返回值都使用协议里的字段名（out_trade_no、notify_url……），SDK 负责补上 pid、timestamp、sign、sign_type，
 * 并在 V2 接口成功时用平台公钥校验响应签名。金额一律传字符串（例如 '1.00'），传浮点数会被拒绝。
 */
class Client
{
    /** 通知处理成功后应当原样输出的响应体。 */
    public const NOTIFY_SUCCESS = 'success';

    // 金额：元，字符串，最多两位小数。SDK 不做任何金额运算，只检查格式。
    private const MONEY_RE = '/\A[0-9]+(\.[0-9]{1,2})?\z/';

    /** @var string */
    private $baseUrl;
    /** @var string */
    private $pid;
    /** @var string */
    private $key;
    /** @var mixed|null openssl 私钥句柄 */
    private $privateKey;
    /** @var mixed|null openssl 公钥句柄 */
    private $platformPublicKey;
    /** @var int */
    private $timeout;
    /** @var int */
    private $responseMaxSkew;
    /** @var string auto / curl / stream */
    private $http;

    /**
     * @param array $config
     *   base_url            接口根地址，例如 https://pay.example.com/
     *   pid                 商户 ID
     *   key                 商户 MD5 密钥（V1 接口、V1 通知验签）
     *   private_key         商户 RSA 私钥：Base64(PKCS#8 DER) 或 PEM（V2 接口）
     *   platform_public_key 平台公钥：Base64(X.509 DER) 或 PEM（V2 响应与通知验签）
     *   timeout             单次请求的超时（秒），默认 10
     *   response_max_skew   V2 响应时间戳允许的最大偏差（秒），默认 300；0 表示不检查
     *   http                发请求的方式：auto（默认，有 cURL 扩展就用它）、curl、stream
     */
    public function __construct(array $config)
    {
        $baseUrl = (string) ($config['base_url'] ?? '');
        if (!preg_match('#\Ahttps?://#i', $baseUrl)) {
            throw new GoePayException('base_url 必须是 http(s):// 开头的接口根地址');
        }
        $this->baseUrl = substr($baseUrl, -1) === '/' ? $baseUrl : $baseUrl . '/';
        $this->pid = (string) ($config['pid'] ?? '');
        if (!preg_match('/\A[0-9]+\z/', $this->pid)) {
            throw new GoePayException('pid 必须是数字形式的商户 ID');
        }
        $this->key = (string) ($config['key'] ?? '');
        // 密钥在构造时解析：格式不对立刻报错，而不是等到第一笔通知进来
        $privateKey = (string) ($config['private_key'] ?? '');
        $this->privateKey = $privateKey === '' ? null : Sign::loadPrivateKey($privateKey);
        $publicKey = (string) ($config['platform_public_key'] ?? '');
        $this->platformPublicKey = $publicKey === '' ? null : Sign::loadPublicKey($publicKey);
        $this->timeout = max(1, (int) ($config['timeout'] ?? 10));
        $this->responseMaxSkew = (int) ($config['response_max_skew'] ?? 300);
        $this->http = (string) ($config['http'] ?? 'auto');
        if (!in_array($this->http, ['auto', 'curl', 'stream'], true)) {
            throw new GoePayException('http 只能是 auto、curl 或 stream');
        }
        if ($this->http === 'curl' && !function_exists('curl_init')) {
            throw new GoePayException('未安装 cURL 扩展');
        }
    }

    /**
     * var_dump / print_r 时不输出任何密钥。
     */
    public function __debugInfo(): array
    {
        return ['baseUrl' => $this->baseUrl, 'pid' => $this->pid];
    }

    // ------------------------------------------------------------ V1（MD5）

    /** V1 页面跳转支付的提交地址。 */
    public function v1SubmitEndpoint(): string
    {
        return $this->baseUrl . 'submit.php';
    }

    /** 页面跳转支付的表单参数（已签名）。把它们作为隐藏字段 POST 到 v1SubmitEndpoint()。 */
    public function v1SubmitParams(array $order): array
    {
        return $this->signV1($order);
    }

    /** 页面跳转支付的完整地址（GET 跳转用）。 */
    public function v1SubmitUrl(array $order): string
    {
        return $this->v1SubmitEndpoint() . '?' . self::encode($this->signV1($order));
    }

    /** API 下单（mapi.php）。返回 trade_no 以及 payurl / qrcode / urlscheme 三者之一。 */
    public function v1Create(array $order): array
    {
        return $this->post('mapi.php', $this->signV1($order), 1, false);
    }

    /** 查询商户信息（api.php?act=query）。 */
    public function v1MerchantInfo(): array
    {
        return $this->v1Api('query', [], 1);
    }

    /** 查询结算记录（act=settle）。可选 limit、page 或 offset。没有记录时平台返回失败码。 */
    public function v1Settlements(array $params = []): array
    {
        return $this->v1Api('settle', $params, 1);
    }

    /** 查询单个订单（act=order）。传 trade_no 或 out_trade_no。 */
    public function v1QueryOrder(array $params): array
    {
        return $this->v1Api('order', $params, 1);
    }

    /** 批量查询订单（act=orders）。可选 limit（最大 50）、page。 */
    public function v1Orders(array $params = []): array
    {
        return $this->v1Api('orders', $params, 1);
    }

    /**
     * 订单退款（act=refund）。传 trade_no 或 out_trade_no，以及 money。
     * 这个接口的成功码是 0，SDK 已处理。它没有退款单号，不能安全重试。
     */
    public function v1Refund(array $params): array
    {
        return $this->v1Api('refund', $params, 0);
    }

    // ------------------------------------------------------------ V2（RSA）

    /** V2 页面跳转支付的提交地址。 */
    public function submitEndpoint(): string
    {
        return $this->baseUrl . 'api/pay/submit';
    }

    /** 页面跳转支付的表单参数（已签名，含 timestamp；请在生成后 5 分钟内提交）。 */
    public function submitParams(array $order): array
    {
        return $this->signV2($order);
    }

    /** 页面跳转支付的完整地址（GET 跳转用）。 */
    public function submitUrl(array $order): string
    {
        return $this->submitEndpoint() . '?' . self::encode($this->signV2($order));
    }

    /** 统一下单。返回 trade_no、pay_type、pay_info。 */
    public function create(array $order): array
    {
        return $this->v2('api/pay/create', $order);
    }

    /** 订单查询。传 trade_no 或 out_trade_no。 */
    public function query(array $params): array
    {
        return $this->v2('api/pay/query', $params);
    }

    /** 订单退款。传 trade_no 或 out_trade_no、money，建议带 out_refund_no（幂等键）。 */
    public function refund(array $params): array
    {
        return $this->v2('api/pay/refund', $params);
    }

    /** 退款查询。传 refund_no 或 out_refund_no。status 为 1 才是退款成功。 */
    public function refundQuery(array $params): array
    {
        return $this->v2('api/pay/refundquery', $params);
    }

    /** 关闭未支付的订单。传 trade_no 或 out_trade_no。 */
    public function close(array $params): array
    {
        return $this->v2('api/pay/close', $params);
    }

    /** 查询商户信息。 */
    public function merchantInfo(): array
    {
        return $this->v2('api/merchant/info', []);
    }

    /** 查询订单列表。可选 offset、limit（最大 50）、status。 */
    public function merchantOrders(array $params = []): array
    {
        return $this->v2('api/merchant/orders', $params);
    }

    /** 发起代付。type、account、money 必填，建议带 out_biz_no（幂等键）。status 为 0 表示处理中，不是失败。 */
    public function transferSubmit(array $params): array
    {
        return $this->v2('api/transfer/submit', $params);
    }

    /** 查询代付。传 biz_no 或 out_biz_no。 */
    public function transferQuery(array $params): array
    {
        return $this->v2('api/transfer/query', $params);
    }

    /** 查询可用于代付的余额。 */
    public function transferBalance(): array
    {
        return $this->v2('api/transfer/balance', []);
    }

    // ------------------------------------------------------------ 通知

    /**
     * 校验支付结果通知（异步通知与同步跳转通用）。
     *
     * 传入收到的全部查询参数（通常就是 $_GET）。按 sign_type 选择算法：RSA 用平台公钥，MD5 用商户密钥；
     * 没有配置对应密钥、sign_type 不认识、签名不对都返回 false，不会抛出异常。
     * 验签通过后仍需判断 trade_status === 'TRADE_SUCCESS' 并核对订单金额。
     */
    public function verifyNotify(array $params): bool
    {
        // 平台的 RSA 密钥由所有商户共用：别的商户收到的真实通知签名同样有效，必须核对 pid
        $pid = $params['pid'] ?? null;
        if (!is_scalar($pid) || (string) $pid !== $this->pid) {
            return false;
        }
        $signType = $params['sign_type'] ?? null;
        if ($signType === 'RSA') {
            return $this->platformPublicKey !== null && Sign::rsaVerify($params, $this->platformPublicKey);
        }
        if ($signType === 'MD5') {
            return $this->key !== '' && Sign::md5Verify($params, $this->key);
        }
        return false;
    }

    // ------------------------------------------------------------ 参数与签名

    private static function clean(array $params): array
    {
        $out = [];
        foreach ($params as $k => $v) {
            $k = (string) $k;
            if ($v === null || $k === 'sign' || $k === 'sign_type') {
                continue;
            }
            if ($k === 'money') {
                if (!is_string($v) || !preg_match(self::MONEY_RE, $v)) {
                    throw new GoePayException("金额(money)必须是字符串，单位元，最多两位小数，例如 '1.00'");
                }
                $out[$k] = $v;
            } elseif (is_string($v)) {
                $out[$k] = $v;
            } elseif (is_int($v)) {
                $out[$k] = (string) $v;
            } else {
                throw new GoePayException('参数 ' . $k . ' 必须是字符串或整数');
            }
        }
        return $out;
    }

    private function signV1(array $params): array
    {
        if ($this->key === '') {
            throw new GoePayException('V1 接口需要商户密钥（key）');
        }
        $p = self::clean($params);
        $p['pid'] = $this->pid;
        $p['sign'] = Sign::md5($p, $this->key);
        $p['sign_type'] = 'MD5';
        return $p;
    }

    private function signV2(array $params): array
    {
        if ($this->privateKey === null) {
            throw new GoePayException('V2 接口需要商户 RSA 私钥（private_key）');
        }
        $p = self::clean($params);
        $p['pid'] = $this->pid;
        $p['timestamp'] = (string) time();
        $p['sign'] = Sign::rsa($p, $this->privateKey);
        $p['sign_type'] = 'RSA';
        return $p;
    }

    private static function encode(array $params): string
    {
        return http_build_query($params, '', '&', PHP_QUERY_RFC1738);
    }

    private function v2(string $path, array $params): array
    {
        if ($this->platformPublicKey === null) {
            throw new GoePayException('V2 接口需要平台公钥（platform_public_key）来校验响应');
        }
        return $this->post($path, $this->signV2($params), 0, true);
    }

    private function v1Api(string $act, array $params, int $okCode): array
    {
        if ($this->key === '') {
            throw new GoePayException('V1 接口需要商户密钥（key）');
        }
        $form = self::clean($params);
        // 密钥放在请求体里，不出现在地址（访问日志）中
        $form['pid'] = $this->pid;
        $form['key'] = $this->key;
        return $this->post('api.php?act=' . $act, $form, $okCode, false);
    }

    // ------------------------------------------------------------ HTTP

    private function post(string $path, array $form, int $okCode, bool $signed): array
    {
        $url = $this->baseUrl . $path;
        $body = self::encode($form);
        $useCurl = $this->http === 'curl' || ($this->http === 'auto' && function_exists('curl_init'));
        $res = $useCurl ? $this->sendCurl($url, $body) : $this->sendStream($url, $body);
        $status = $res[0];
        $retryAfter = $res[1];
        $text = $res[2];

        try {
            $parsed = Sign::parseResponse($text);
        } catch (GoePayException $e) {
            throw new ResponseException('GoePay 返回了无法解析的响应（HTTP ' . $status . '）', $status, substr($text, 0, 200));
        }
        $data = $parsed[0];
        $signParams = $parsed[1];
        if (!isset($data['code']) || !is_int($data['code'])) {
            throw new ResponseException('GoePay 的响应缺少 code（HTTP ' . $status . '）', $status, substr($text, 0, 200));
        }
        $code = $data['code'];
        if ($code !== $okCode || $status < 200 || $status > 299) {
            $msg = isset($data['msg']) && is_string($data['msg']) ? $data['msg'] : '';
            throw new ApiException($code, $msg, $status, $retryAfter, $data);
        }
        if ($signed) {
            $this->verifyResponse($signParams);
        }
        return $data;
    }

    private function verifyResponse(array $signParams): void
    {
        if (($signParams['sign_type'] ?? '') !== 'RSA' || !Sign::rsaVerify($signParams, $this->platformPublicKey)) {
            throw new SignatureException('平台响应验签失败');
        }
        if ($this->responseMaxSkew > 0) {
            $ts = (string) ($signParams['timestamp'] ?? '');
            if (!preg_match('/\A[0-9]{1,12}\z/', $ts) || abs(time() - (int) $ts) > $this->responseMaxSkew) {
                throw new SignatureException('平台响应的时间戳超出允许范围');
            }
        }
    }

    /**
     * @return array{0: int, 1: int|null, 2: string} [HTTP 状态码, Retry-After 秒数, 响应体]
     */
    private function sendCurl(string $url, string $body): array
    {
        $ch = curl_init($url);
        if ($ch === false) {
            throw new GoePayException('请求 GoePay 失败：无法初始化 cURL');
        }
        $options = [
            CURLOPT_POST => true,
            CURLOPT_POSTFIELDS => $body,
            CURLOPT_RETURNTRANSFER => true,
            CURLOPT_HEADER => true,
            CURLOPT_FOLLOWLOCATION => false, // 不跟随重定向：凭据不会被带到别的地址
            CURLOPT_CONNECTTIMEOUT => $this->timeout,
            CURLOPT_TIMEOUT => $this->timeout,
            CURLOPT_HTTPHEADER => [
                'Content-Type: application/x-www-form-urlencoded',
                'Accept: application/json',
                'Expect:',
            ],
        ];
        if (defined('CURLOPT_PROTOCOLS')) {
            $options[CURLOPT_PROTOCOLS] = CURLPROTO_HTTP | CURLPROTO_HTTPS;
        }
        curl_setopt_array($ch, $options);
        $raw = curl_exec($ch);
        if (!is_string($raw)) {
            // curl_error 的文本只描述网络错误，不含请求体
            throw new GoePayException('请求 GoePay 失败：' . curl_error($ch));
        }
        $status = (int) curl_getinfo($ch, CURLINFO_RESPONSE_CODE);
        $headerSize = (int) curl_getinfo($ch, CURLINFO_HEADER_SIZE);
        $headers = substr($raw, 0, $headerSize);
        $retryAfter = preg_match('/^Retry-After:\s*([0-9]+)\s*$/mi', $headers, $m) ? (int) $m[1] : null;
        return [$status, $retryAfter, (string) substr($raw, $headerSize)];
    }

    /**
     * 没有 cURL 扩展时使用 PHP 自带的 HTTP 流（需要 allow_url_fopen=On）。
     * 这里的超时是连接与每次读取的超时，不是整个请求的总时长。
     *
     * @return array{0: int, 1: int|null, 2: string}
     */
    private function sendStream(string $url, string $body): array
    {
        $context = stream_context_create([
            'http' => [
                'method' => 'POST',
                'header' => "Content-Type: application/x-www-form-urlencoded\r\nAccept: application/json\r\nConnection: close\r\n",
                'content' => $body,
                'timeout' => $this->timeout,
                'ignore_errors' => true, // 4xx / 5xx 也读取响应体（里面可能是协议形状的 JSON）
                'follow_location' => 0,
                'protocol_version' => 1.1,
            ],
        ]);
        $fp = @fopen($url, 'rb', false, $context);
        if ($fp === false) {
            throw new GoePayException('请求 GoePay 失败：连接失败或超时');
        }
        $text = stream_get_contents($fp);
        $meta = stream_get_meta_data($fp);
        fclose($fp);
        $headers = isset($meta['wrapper_data']) && is_array($meta['wrapper_data']) ? $meta['wrapper_data'] : [];
        if (!is_string($text) || !empty($meta['timed_out']) || !isset($headers[0])) {
            throw new GoePayException('请求 GoePay 失败：读取响应失败或超时');
        }
        $status = preg_match('#\AHTTP/\S+\s+([0-9]{3})#', (string) $headers[0], $m) ? (int) $m[1] : 0;
        $retryAfter = null;
        foreach ($headers as $line) {
            if (preg_match('/\ARetry-After:\s*([0-9]+)\s*\z/i', (string) $line, $m)) {
                $retryAfter = (int) $m[1];
            }
        }
        return [$status, $retryAfter, $text];
    }
}
