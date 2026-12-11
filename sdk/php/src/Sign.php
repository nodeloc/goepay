<?php

declare(strict_types=1);

namespace GoePay;

/**
 * 签名与验签。
 *
 * 规则（V1、V2 共用）：
 *   1. 去掉 sign、sign_type、值为空字符串的参数、数组型参数（键名带 [ 或值不是标量）；
 *   2. 按键名的字节序升序；
 *   3. 以 k=v 用 & 连接，值保持原样，不做 URL 编码。
 * V1：md5(待签名串 + 商户密钥) 的小写十六进制。
 * V2：SHA256withRSA（PKCS#1 v1.5），标准 Base64；使用 openssl 扩展。
 */
final class Sign
{
    private function __construct()
    {
    }

    /**
     * 生成待签名串。参数值应为字符串或整数。
     */
    public static function content(array $params): string
    {
        $pairs = [];
        foreach ($params as $k => $v) {
            $k = (string) $k;
            if ($k === 'sign' || $k === 'sign_type' || strpos($k, '[') !== false) {
                continue;
            }
            if (is_int($v)) {
                $v = (string) $v;
            }
            if (!is_string($v) || $v === '') {
                continue;
            }
            $pairs[$k] = $v;
        }
        // SORT_STRING：按字节比较键名（纯数字的键名也当作字符串）
        ksort($pairs, SORT_STRING);
        $parts = [];
        foreach ($pairs as $k => $v) {
            $parts[] = $k . '=' . $v;
        }
        return implode('&', $parts);
    }

    /**
     * V1 签名。
     */
    public static function md5(array $params, string $key): string
    {
        if ($key === '') {
            throw new GoePayException('未提供商户密钥（key）');
        }
        return md5(self::content($params) . $key);
    }

    /**
     * 校验 V1 签名（常数时间比较）。签名取自 $params['sign']，协议约定为 32 位小写十六进制。
     */
    public static function md5Verify(array $params, string $key): bool
    {
        $got = $params['sign'] ?? null;
        if (!is_string($got) || strlen($got) !== 32 || $key === '') {
            return false;
        }
        return hash_equals(self::md5($params, $key), $got);
    }

    /**
     * 把 Base64 编码的 DER 补成 PEM；已经是 PEM 的原样返回。
     */
    public static function toPem(string $key, string $label): string
    {
        $key = trim($key);
        if (strpos($key, '-----BEGIN') !== false) {
            return $key;
        }
        $b64 = preg_replace('/\s+/', '', $key);
        return '-----BEGIN ' . $label . "-----\n" . chunk_split((string) $b64, 64, "\n") . '-----END ' . $label . "-----\n";
    }

    /**
     * 解析商户 RSA 私钥：Base64 编码的 PKCS#8 DER（商户中心给出的格式），或完整的 PEM；兼容 PKCS#1。
     *
     * @param string $key
     * @return mixed openssl 密钥句柄（PHP 8 为 OpenSSLAsymmetricKey，PHP 7 为 resource）
     */
    public static function loadPrivateKey(string $key)
    {
        $handle = trim($key) === '' ? false : openssl_pkey_get_private(self::toPem($key, 'PRIVATE KEY'));
        if ($handle === false && trim($key) !== '' && strpos($key, '-----BEGIN') === false) {
            // Base64 里装的是 PKCS#1（OpenSSL 3 的 `openssl pkey -outform DER` 输出的就是它）
            $handle = openssl_pkey_get_private(self::toPem($key, 'RSA PRIVATE KEY'));
        }
        self::drainOpensslErrors();
        if ($handle === false || !self::isRsa($handle)) {
            // 错误信息里不带密钥内容
            throw new GoePayException('商户 RSA 私钥格式不正确：需要 Base64 编码的 PKCS#8 DER 或 PEM');
        }
        return $handle;
    }

    /**
     * 解析平台公钥：Base64 编码的 X.509（SubjectPublicKeyInfo）DER，或完整的 PEM；兼容 PKCS#1。
     *
     * @param string $key
     * @return mixed openssl 密钥句柄
     */
    public static function loadPublicKey(string $key)
    {
        $handle = trim($key) === '' ? false : openssl_pkey_get_public(self::toPem($key, 'PUBLIC KEY'));
        if ($handle === false && trim($key) !== '' && strpos($key, '-----BEGIN') === false) {
            $handle = openssl_pkey_get_public(self::toPem($key, 'RSA PUBLIC KEY'));
        }
        self::drainOpensslErrors();
        if ($handle === false || !self::isRsa($handle)) {
            throw new GoePayException('平台公钥格式不正确：需要 Base64 编码的 X.509 DER 或 PEM');
        }
        return $handle;
    }

    /**
     * V2 签名：用商户私钥对待签名串做 SHA256withRSA，返回 Base64。
     *
     * @param array $params
     * @param mixed $privateKey 密钥文本，或 loadPrivateKey() 返回的句柄
     */
    public static function rsa(array $params, $privateKey): string
    {
        $handle = is_string($privateKey) ? self::loadPrivateKey($privateKey) : $privateKey;
        $signature = '';
        $ok = openssl_sign(self::content($params), $signature, $handle, OPENSSL_ALGO_SHA256);
        self::drainOpensslErrors();
        if (!$ok) {
            throw new GoePayException('RSA 签名失败');
        }
        return base64_encode($signature);
    }

    /**
     * 用平台公钥校验平台的通知或响应。签名取自 $params['sign']。
     *
     * @param array $params
     * @param mixed $platformPublicKey 密钥文本，或 loadPublicKey() 返回的句柄
     */
    public static function rsaVerify(array $params, $platformPublicKey): bool
    {
        $handle = is_string($platformPublicKey) ? self::loadPublicKey($platformPublicKey) : $platformPublicKey;
        $sig = $params['sign'] ?? null;
        if (!is_string($sig) || trim($sig) === '') {
            return false;
        }
        // 经 URL 传递时 Base64 里的 + 可能被还原成空格
        $raw = base64_decode(str_replace(' ', '+', trim($sig)), true);
        if ($raw === false || $raw === '') {
            return false;
        }
        $result = openssl_verify(self::content($params), $raw, $handle, OPENSSL_ALGO_SHA256);
        self::drainOpensslErrors();
        return $result === 1;
    }

    /**
     * 把查询串转成参数表：同名参数取最后一个，键名保持原样（不做 PHP 对 . 和空格的改写）。
     * 在 PHP 的 Web 环境里通常直接用 $_GET 即可。
     */
    public static function paramsFromQuery(string $query): array
    {
        if ($query !== '' && $query[0] === '?') {
            $query = substr($query, 1);
        }
        $out = [];
        foreach (explode('&', $query) as $pair) {
            if ($pair === '') {
                continue;
            }
            $kv = explode('=', $pair, 2);
            $out[urldecode($kv[0])] = isset($kv[1]) ? urldecode($kv[1]) : '';
        }
        return $out;
    }

    /**
     * 解析接口返回的 JSON，并取出参与签名的字段。
     *
     * 返回 [data, signParams]：signParams 只含顶层的字符串与整数，null、数组、对象、布尔不参与
     * （平台不会返回浮点数；万一出现，它不参与签名，验签会失败）。
     *
     * @return array{0: array, 1: array}
     * @throws GoePayException 响应不是 JSON 对象
     */
    public static function parseResponse(string $body): array
    {
        $data = json_decode($body, true, 64, JSON_BIGINT_AS_STRING);
        if (!is_array($data) || substr(ltrim($body), 0, 1) !== '{') {
            throw new GoePayException('响应不是 JSON 对象');
        }
        $signParams = [];
        foreach ($data as $k => $v) {
            if (is_string($v)) {
                $signParams[(string) $k] = $v;
            } elseif (is_int($v)) {
                $signParams[(string) $k] = (string) $v;
            }
        }
        return [$data, $signParams];
    }

    /**
     * 校验一份 V2 成功响应的平台签名。
     *
     * @param string $body 响应体原文
     * @param mixed $platformPublicKey 密钥文本或句柄
     */
    public static function verifyResponse(string $body, $platformPublicKey): bool
    {
        try {
            $parsed = self::parseResponse($body);
        } catch (GoePayException $e) {
            return false;
        }
        $signParams = $parsed[1];
        if (($signParams['sign_type'] ?? '') !== 'RSA') {
            return false;
        }
        return self::rsaVerify($signParams, $platformPublicKey);
    }

    /**
     * @param mixed $handle
     */
    private static function isRsa($handle): bool
    {
        $details = openssl_pkey_get_details($handle);
        return is_array($details) && isset($details['type']) && $details['type'] === OPENSSL_KEYTYPE_RSA;
    }

    private static function drainOpensslErrors(): void
    {
        while (openssl_error_string() !== false) {
            // 清空 openssl 的错误队列，避免影响调用方
        }
    }
}
