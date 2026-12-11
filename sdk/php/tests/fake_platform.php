<?php
// 测试用的假平台，由 tests/run.php 通过 PHP 内置服务器启动（php -S 127.0.0.1:端口 tests/fake_platform.php）。
// 用 vectors.json 里仅供测试的密钥校验请求签名、给响应签名；out_trade_no / trade_no 里的关键字决定应答方式。

declare(strict_types=1);

require __DIR__ . '/../autoload.php';

use GoePay\Sign;

$vectors = json_decode((string) file_get_contents(__DIR__ . '/../../testdata/vectors.json'), true);
$path = (string) parse_url($_SERVER['REQUEST_URI'], PHP_URL_PATH);
$params = Sign::paramsFromQuery((string) file_get_contents('php://input'));
$mode = (string) ($params['trade_no'] ?? ($params['out_trade_no'] ?? ''));

function reply(int $status, array $json, array $headers = []): void
{
    http_response_code($status);
    header('Content-Type: application/json; charset=utf-8');
    foreach ($headers as $h) {
        header($h);
    }
    echo json_encode($json, JSON_UNESCAPED_UNICODE | JSON_UNESCAPED_SLASHES);
}

function signed(array $json, array $vectors, ?int $ts = null): array
{
    $json['timestamp'] = (string) ($ts ?? time());
    $json['sign_type'] = 'RSA';
    $flat = array_filter($json, static function ($v) {
        return is_string($v) || is_int($v);
    });
    $json['sign'] = Sign::rsa($flat, $vectors['rsa']['platform']['private_key']);
    return $json;
}

// 回显收到的请求，供测试断言
$echo = [
    'method' => $_SERVER['REQUEST_METHOD'],
    'path' => $path,
    'query' => (string) parse_url($_SERVER['REQUEST_URI'], PHP_URL_QUERY),
    'content_type' => $_SERVER['CONTENT_TYPE'] ?? '',
    'params' => $params,
];

if ($mode === 'MODE-html') {
    http_response_code(502);
    echo '<html>Bad Gateway</html>';
    return;
}
if ($mode === 'MODE-limited') {
    reply(429, ['code' => -1, 'msg' => '请求过于频繁，请稍后再试'], ['Retry-After: 60']);
    return;
}
if ($mode === 'MODE-redirect') {
    http_response_code(307);
    header('Location: /mapi.php?redirected=1');
    return;
}
if ($mode === 'MODE-slow') {
    sleep(4);
    reply(200, ['code' => 1]);
    return;
}

if ($path === '/mapi.php') {
    if (!Sign::md5Verify($params, $vectors['md5_key'])) {
        reply(200, ['code' => -3, 'msg' => 'MD5签名校验失败']);
        return;
    }
    reply(200, ['code' => 1, 'trade_no' => '2026010112000012345', 'qrcode' => 'https://qr.example.com/abc', 'echo' => $echo]);
    return;
}
if ($path === '/api.php') {
    if (($params['key'] ?? '') !== $vectors['md5_key'] || strpos($_SERVER['REQUEST_URI'], $vectors['md5_key']) !== false) {
        reply(200, ['code' => -3, 'msg' => '商户密钥错误']);
        return;
    }
    $act = $_GET['act'] ?? '';
    if ($act === 'refund') {
        reply(200, ['code' => 0, 'msg' => '退款成功！退款金额¥1.00', 'echo' => $echo]);
        return;
    }
    reply(200, ['code' => 1, 'msg' => 'succ', 'status' => 1, 'echo' => $echo]);
    return;
}

// V2
if (!Sign::rsaVerify($params, $vectors['rsa']['merchant']['public_key'])) {
    reply(200, ['code' => -3, 'msg' => 'RSA签名校验失败']);
    return;
}
if ($mode === 'MODE-unsigned') {
    reply(200, ['code' => 0, 'status' => 1]);
    return;
}
if ($mode === 'MODE-stale') {
    reply(200, signed(['code' => 0, 'status' => 1], $vectors, time() - 3600));
    return;
}
if ($mode === 'MODE-tamper') {
    $json = signed(['code' => 0, 'status' => 0, 'money' => '1.00'], $vectors);
    $json['status'] = 1; // 签名之后被改动
    reply(200, $json);
    return;
}
reply(200, signed(['code' => 0, 'msg' => 'ok', 'trade_no' => '2026010112000012345', 'pay_type' => 'qrcode', 'pay_info' => 'https://qr.example.com/abc', 'pid' => 1000, 'data' => [], 'echo' => $echo], $vectors));
