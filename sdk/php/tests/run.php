<?php
// SDK 的单元测试。不依赖 PHPUnit：php tests/run.php（失败时退出码非 0）。
//
// 1. 签名向量：与 Go / Python / Node SDK 共用 sdk/testdata/vectors.json（其中的密钥仅供测试）。
// 2. 客户端：用 PHP 内置服务器启动一个假平台（tests/fake_platform.php），分别用 cURL 与 HTTP 流两种方式请求。

declare(strict_types=1);

require __DIR__ . '/../autoload.php';

use GoePay\ApiException;
use GoePay\Client;
use GoePay\GoePayException;
use GoePay\ResponseException;
use GoePay\Sign;
use GoePay\SignatureException;

$failures = 0;
$checks = 0;

function check(bool $ok, string $what): void
{
    global $failures, $checks;
    $checks++;
    if (!$ok) {
        $failures++;
        fwrite(STDERR, "FAIL: {$what}\n");
    }
}

function same($got, $want, string $what): void
{
    check($got === $want, $what . '：got ' . var_export($got, true) . ' want ' . var_export($want, true));
}

/** 断言 $fn 抛出 $class 的异常，返回该异常。 */
function throws(string $class, callable $fn, string $what): ?Throwable
{
    try {
        $fn();
    } catch (Throwable $e) {
        check($e instanceof $class, $what . '：应抛出 ' . $class . '，得到 ' . get_class($e) . '（' . $e->getMessage() . '）');
        return $e;
    }
    check(false, $what . '：应抛出 ' . $class);
    return null;
}

$vectors = json_decode((string) file_get_contents(__DIR__ . '/../../testdata/vectors.json'), true);
$md5Key = $vectors['md5_key'];
$merchant = $vectors['rsa']['merchant'];
$platform = $vectors['rsa']['platform'];
$base = 'https://pay.example.com';

// ---------------------------------------------------------------- 签名向量
check(count($vectors['sign_cases']) >= 10, '测试向量应完整');
foreach ($vectors['sign_cases'] as $c) {
    $key = $c['md5_key'] ?? $md5Key;
    same(Sign::content($c['params']), $c['content'], $c['name'] . '（待签名串）');
    same(Sign::md5($c['params'], $key), $c['md5'], $c['name'] . '（MD5）');
    check(Sign::md5Verify($c['params'] + ['sign' => $c['md5']], $key) || isset($c['params']['sign']), $c['name'] . '（MD5 验签）');
    same(Sign::rsa($c['params'], $merchant['private_key']), $c['rsa'], $c['name'] . '（RSA）');
    $withSig = $c['params'];
    $withSig['sign'] = $c['rsa'];
    check(Sign::rsaVerify($withSig, $merchant['public_key']), $c['name'] . '（RSA 验签）');
    $withSig['sign'] = $c['md5'];
    check(Sign::md5Verify($withSig, $key), $c['name'] . '（MD5 验签，覆盖 sign）');
}

// PEM 与 Base64(DER) 等价；带空白的 Base64 也能识别
$c = $vectors['sign_cases'][0];
same(Sign::rsa($c['params'], $vectors['rsa']['merchant_private_pem']), $c['rsa'], 'PEM 私钥');
Sign::loadPublicKey($vectors['rsa']['platform_public_pem']);
// PKCS#1（OpenSSL 3 的 openssl pkey -outform DER 输出的格式）
same(Sign::rsa($c['params'], $vectors['rsa']['merchant_private_pkcs1']), $c['rsa'], 'PKCS#1 私钥');
$v2n = null;
foreach ($vectors['notify_cases'] as $nc) {
    if ($nc['name'] === 'V2 通知') {
        $v2n = Sign::paramsFromQuery($nc['query']);
    }
}
check($v2n !== null && Sign::rsaVerify($v2n, $vectors['rsa']['platform_public_pkcs1']), 'PKCS#1 公钥');
Sign::loadPublicKey(' ' . substr($platform['public_key'], 0, 64) . "\n" . substr($platform['public_key'], 64) . "\r\n");
$bad = 'AAAASECRETSECRETSECRET';
foreach (['', $bad, "-----BEGIN PRIVATE KEY-----\n{$bad}\n-----END PRIVATE KEY-----"] as $text) {
    $e = throws(GoePayException::class, static function () use ($text) {
        Sign::loadPrivateKey($text);
    }, '错误的私钥');
    check($e !== null && strpos($e->getMessage(), $bad) === false, '错误信息不应包含密钥内容');
    throws(GoePayException::class, static function () use ($text) {
        Sign::loadPublicKey($text);
    }, '错误的公钥');
}
throws(GoePayException::class, static function () use ($merchant) {
    Sign::loadPrivateKey($merchant['public_key']);
}, '公钥不应被当作私钥');
throws(GoePayException::class, static function () use ($merchant) {
    Sign::loadPublicKey($merchant['private_key']);
}, '私钥不应被当作公钥');

// 整数与字符串等价，非标量不参与签名
same(Sign::content(['pid' => 1000, 'status' => 0, 'data' => [1, 2], 'n' => null, 'b' => true, 'f' => 1.5]), 'pid=1000&status=0', '标量规则');

// 篡改
$c = $vectors['sign_cases'][1];
$good = $c['params'];
$good['sign'] = $c['md5'];
check(!Sign::md5Verify(['money' => '0.01'] + $good, $md5Key), 'MD5 篡改金额');
check(!Sign::md5Verify($good, $md5Key . 'x'), 'MD5 错误密钥');
check(!Sign::md5Verify($good, ''), 'MD5 空密钥');
check(!Sign::md5Verify(['sign' => substr($c['md5'], 0, 31)] + $good, $md5Key), 'MD5 截断');
check(!Sign::md5Verify(['sign' => strtoupper($c['md5'])] + $good, $md5Key), 'MD5 大写');
check(!Sign::md5Verify(['sign' => ['a']] + $good, $md5Key), 'MD5 签名是数组');
$goodRsa = $c['params'];
$goodRsa['sign'] = $c['rsa'];
check(!Sign::rsaVerify(['money' => '0.01'] + $goodRsa, $merchant['public_key']), 'RSA 篡改金额');
check(!Sign::rsaVerify(['sign' => 'not base64!'] + $goodRsa, $merchant['public_key']), 'RSA 非 Base64');
check(!Sign::rsaVerify($goodRsa, $platform['public_key']), 'RSA 错误公钥');
check(!Sign::rsaVerify($c['params'], $merchant['public_key']) || isset($c['params']['sign']), 'RSA 缺少签名');

// ---------------------------------------------------------------- 通知
$both = new Client(['base_url' => $base, 'pid' => 1000, 'key' => $md5Key, 'platform_public_key' => $platform['public_key']]);
$rsaOnly = new Client(['base_url' => $base, 'pid' => 1000, 'platform_public_key' => $platform['public_key']]);
$md5Only = new Client(['base_url' => $base, 'pid' => 1000, 'key' => $md5Key]);
check(count($vectors['notify_cases']) >= 10, '通知向量应完整');
foreach ($vectors['notify_cases'] as $c) {
    $p = Sign::paramsFromQuery($c['query']);
    same($both->verifyNotify($p), $c['valid'], $c['name']);
    // 没有配置对应密钥时一律不通过，也不抛异常
    same($rsaOnly->verifyNotify($p), $c['valid'] && ($p['sign_type'] ?? '') === 'RSA', $c['name'] . '（仅 RSA 配置）');
    same($md5Only->verifyNotify($p), $c['valid'] && ($p['sign_type'] ?? '') === 'MD5', $c['name'] . '（仅 MD5 配置）');
    // PHP 自己解析出的 $_GET 应与 paramsFromQuery 一致
    parse_str($c['query'], $native);
    same($both->verifyNotify($native), $c['valid'], $c['name'] . '（parse_str）');
}
check(!$both->verifyNotify([]), '空通知');
// 平台密钥由所有商户共用：发给别的商户的真实通知不能通过
$other = new Client(['base_url' => $base, 'pid' => 1001, 'key' => $md5Key, 'platform_public_key' => $platform['public_key']]);
foreach ($vectors['notify_cases'] as $c) {
    check(!$other->verifyNotify(Sign::paramsFromQuery($c['query'])), $c['name'] . '（别的商户）');
}

// ---------------------------------------------------------------- 响应
foreach ($vectors['response_cases'] as $c) {
    $parsed = Sign::parseResponse($c['body']);
    same(Sign::content($parsed[1]), $c['content'], $c['name'] . '（待签名串）');
    same(Sign::verifyResponse($c['body'], $platform['public_key']), $c['valid'], $c['name']);
}
foreach (['not json', '[]', 'null', '', '"x"'] as $body) {
    check(!Sign::verifyResponse($body, $platform['public_key']), '非对象响应：' . $body);
}

// ---------------------------------------------------------------- 参数与配置
$order = ['type' => 'alipay', 'out_trade_no' => 'T1', 'notify_url' => 'https://shop.example.com/notify', 'return_url' => 'https://shop.example.com/return', 'name' => '测试 A+B', 'money' => '1.00'];
$full = new Client(['base_url' => $base, 'pid' => 1000, 'key' => $md5Key, 'private_key' => $merchant['private_key']]);
$p1 = $full->v1SubmitParams($order);
same($p1['sign'], Sign::md5($order + ['pid' => '1000'], $md5Key), 'v1SubmitParams 的签名');
same($full->v1SubmitEndpoint(), 'https://pay.example.com/submit.php', 'v1SubmitEndpoint');
$u = parse_url($full->v1SubmitUrl($order));
same($u['path'], '/submit.php', 'v1SubmitUrl 的路径');
check(Sign::md5Verify(Sign::paramsFromQuery($u['query']), $md5Key), 'v1SubmitUrl 里的签名可验证');
$u = parse_url($full->submitUrl($order));
$p2 = Sign::paramsFromQuery($u['query']);
same($u['path'], '/api/pay/submit', 'submitUrl 的路径');
same($p2['name'], '测试 A+B', 'submitUrl 的参数经编码后可还原');
check($p2['sign_type'] === 'RSA' && Sign::rsaVerify($p2, $merchant['public_key']), 'submitUrl 里的签名可验证');
same($full->submitEndpoint(), 'https://pay.example.com/api/pay/submit', 'submitEndpoint');

foreach ([1, 1.5, '1.234', '-1', '1e2', ' 1.00', '', '1.', "1.00\n", true] as $money) {
    throws(GoePayException::class, static function () use ($full, $money) {
        $full->v1SubmitParams(['money' => $money]);
    }, '金额 ' . var_export($money, true) . ' 应被拒绝');
}
foreach (['1', '1.5', '1.50', '0.01'] as $money) {
    $full->v1SubmitParams(['money' => $money]);
}
throws(GoePayException::class, static function () use ($full) {
    $full->v1SubmitParams(['money' => '1.00', 'flag' => true]);
}, '布尔参数应被拒绝');
throws(GoePayException::class, static function () use ($md5Only) {
    $md5Only->submitParams(['money' => '1.00']);
}, '没有私钥时 V2 应报错');
throws(GoePayException::class, static function () use ($full) {
    $full->query(['trade_no' => '1']);
}, '没有平台公钥时 V2 应报错');
throws(GoePayException::class, static function () use ($rsaOnly) {
    $rsaOnly->v1MerchantInfo();
}, '没有密钥时 V1 应报错');
throws(GoePayException::class, static function () {
    new Client(['base_url' => 'pay.example.com', 'pid' => 1000]);
}, 'base_url 格式');
throws(GoePayException::class, static function () use ($base) {
    new Client(['base_url' => $base, 'pid' => 'abc']);
}, 'pid 格式');
$e = throws(GoePayException::class, static function () use ($base, $bad) {
    new Client(['base_url' => $base, 'pid' => 1000, 'private_key' => $bad]);
}, '私钥格式');
check($e !== null && strpos($e->getMessage(), $bad) === false, '配置错误信息不应包含密钥');

ob_start();
var_dump($full);
print_r($full);
$dump = (string) ob_get_clean();
check(strpos($dump, $md5Key) === false, 'var_dump / print_r 不应输出密钥');

// ---------------------------------------------------------------- 客户端（假平台）
function freePort(): int
{
    $sock = stream_socket_server('tcp://127.0.0.1:0');
    $name = stream_socket_get_name($sock, false);
    fclose($sock);
    return (int) substr($name, strrpos($name, ':') + 1);
}

$port = freePort();
$proc = proc_open(
    [PHP_BINARY, '-S', '127.0.0.1:' . $port, __DIR__ . '/fake_platform.php'],
    [0 => ['file', '/dev/null', 'r'], 1 => ['file', '/dev/null', 'w'], 2 => ['file', '/dev/null', 'w']],
    $pipes,
    null,
    ['PHP_CLI_SERVER_WORKERS' => '2'] + getenv()
);
if (!is_resource($proc)) {
    fwrite(STDERR, "无法启动 PHP 内置服务器，跳过客户端测试\n");
} else {
    register_shutdown_function(static function () use ($proc) {
        proc_terminate($proc);
    });
    $up = false;
    for ($i = 0; $i < 50 && !$up; $i++) {
        $conn = @fsockopen('127.0.0.1', $port, $errno, $errstr, 0.2);
        if ($conn !== false) {
            fclose($conn);
            $up = true;
        } else {
            usleep(100000);
        }
    }
    check($up, '假平台应能启动');

    $transports = function_exists('curl_init') ? ['curl', 'stream'] : ['stream'];
    foreach ($transports as $http) {
        $tag = "[{$http}] ";
        $client = new Client([
            'base_url' => 'http://127.0.0.1:' . $port, 'pid' => 1000, 'key' => $md5Key, 'http' => $http, 'timeout' => 2,
            'private_key' => $merchant['private_key'], 'platform_public_key' => $platform['public_key'],
        ]);

        // V2 下单：请求形状与响应验签
        $res = $client->create([
            'method' => 'web', 'type' => 'alipay', 'out_trade_no' => 'T1', 'notify_url' => 'https://shop.example.com/notify',
            'name' => '测试 A+B&C', 'money' => '1.00', 'clientip' => '192.0.2.10', 'param' => null,
        ]);
        same($res['code'], 0, $tag . 'create 的 code');
        same($res['pay_type'], 'qrcode', $tag . 'create 的 pay_type');
        $echo = $res['echo'];
        same($echo['method'], 'POST', $tag . '请求方法');
        same($echo['path'], '/api/pay/create', $tag . '请求路径');
        same($echo['content_type'], 'application/x-www-form-urlencoded', $tag . 'Content-Type');
        same($echo['params']['pid'], '1000', $tag . 'pid');
        same($echo['params']['sign_type'], 'RSA', $tag . 'sign_type');
        same($echo['params']['name'], '测试 A+B&C', $tag . '参数经编码后可还原');
        check(abs((int) $echo['params']['timestamp'] - time()) < 5, $tag . 'timestamp 为当前时间');
        check(!isset($echo['params']['param']), $tag . 'null 参数不发送');

        // V2 各接口的路径
        $paths = [];
        $paths[] = $client->query(['out_trade_no' => 'T1'])['echo']['path'];
        $paths[] = $client->refund(['trade_no' => '1', 'money' => '1.00', 'out_refund_no' => 'R1'])['echo']['path'];
        $paths[] = $client->refundQuery(['out_refund_no' => 'R1'])['echo']['path'];
        $paths[] = $client->close(['trade_no' => '1'])['echo']['path'];
        $paths[] = $client->merchantInfo()['echo']['path'];
        $orders = $client->merchantOrders(['offset' => 0, 'limit' => 50, 'status' => 1]);
        $paths[] = $orders['echo']['path'];
        same($orders['echo']['params']['limit'], '50', $tag . '整数参数转成字符串');
        $paths[] = $client->transferSubmit(['type' => 'alipay', 'account' => 'payee@example.com', 'money' => '2.00', 'out_biz_no' => 'B1'])['echo']['path'];
        $paths[] = $client->transferQuery(['out_biz_no' => 'B1'])['echo']['path'];
        $paths[] = $client->transferBalance()['echo']['path'];
        same($paths, [
            '/api/pay/query', '/api/pay/refund', '/api/pay/refundquery', '/api/pay/close', '/api/merchant/info', '/api/merchant/orders',
            '/api/transfer/submit', '/api/transfer/query', '/api/transfer/balance',
        ], $tag . 'V2 路径');

        // 响应验签失败
        foreach (['MODE-tamper', 'MODE-unsigned', 'MODE-stale'] as $mode) {
            throws(SignatureException::class, static function () use ($client, $mode) {
                $client->query(['trade_no' => $mode]);
            }, $tag . $mode);
        }

        // V1
        $res = $client->v1Create(['type' => 'alipay', 'out_trade_no' => 'T1', 'notify_url' => 'https://shop.example.com/notify', 'name' => '测试', 'money' => '1.00', 'clientip' => '192.0.2.10']);
        same($res['qrcode'], 'https://qr.example.com/abc', $tag . 'v1Create');
        same($res['echo']['params']['sign_type'], 'MD5', $tag . 'v1Create 的 sign_type');
        $acts = [];
        $res = $client->v1QueryOrder(['out_trade_no' => 'T1']);
        same($res['status'], 1, $tag . 'v1QueryOrder');
        $acts[] = $res['echo']['query'];
        $res = $client->v1Refund(['out_trade_no' => 'T1', 'money' => '1.00']);
        same($res['code'], 0, $tag . 'v1Refund 的成功码是 0');
        $acts[] = $res['echo']['query'];
        $acts[] = $client->v1MerchantInfo()['echo']['query'];
        $acts[] = $client->v1Orders(['limit' => 10, 'page' => 2])['echo']['query'];
        $acts[] = $client->v1Settlements()['echo']['query'];
        same($acts, ['act=order', 'act=refund', 'act=query', 'act=orders', 'act=settle'], $tag . 'api.php 的 act（密钥不在地址里）');

        // 失败响应
        $e = throws(ApiException::class, static function () use ($client) {
            $client->v1QueryOrder(['trade_no' => 'MODE-limited']);
        }, $tag . '限速');
        if ($e instanceof ApiException) {
            same([$e->getApiCode(), $e->getHttpStatus(), $e->getRetryAfter()], [-1, 429, 60], $tag . '限速的错误信息');
            check($e->getMsg() !== '' && $e->getResponse()['code'] === -1, $tag . '限速的 msg 与 response');
        }
        $wrongKey = new Client(['base_url' => 'http://127.0.0.1:' . $port, 'pid' => 1000, 'key' => 'WrongKeyForTests0000000000000000', 'http' => $http]);
        $e = throws(ApiException::class, static function () use ($wrongKey) {
            $wrongKey->v1MerchantInfo();
        }, $tag . '密钥错误');
        if ($e instanceof ApiException) {
            same([$e->getApiCode(), $e->getMsg(), $e->getHttpStatus(), $e->getRetryAfter()], [-3, '商户密钥错误', 200, null], $tag . '业务失败的错误信息');
        }
        $e = throws(ResponseException::class, static function () use ($client) {
            $client->v1QueryOrder(['trade_no' => 'MODE-html']);
        }, $tag . '非 JSON 响应');
        if ($e instanceof ResponseException) {
            same($e->getHttpStatus(), 502, $tag . '非 JSON 响应的状态码');
        }
        // 不跟随重定向
        $e = throws(ResponseException::class, static function () use ($client) {
            $client->v1QueryOrder(['trade_no' => 'MODE-redirect']);
        }, $tag . '重定向不应被跟随');
        if ($e instanceof ResponseException) {
            same($e->getHttpStatus(), 307, $tag . '重定向的状态码');
        }
        // 超时
        $fast = new Client(['base_url' => 'http://127.0.0.1:' . $port, 'pid' => 1000, 'key' => $md5Key, 'http' => $http, 'timeout' => 1]);
        $start = microtime(true);
        $e = throws(GoePayException::class, static function () use ($fast) {
            $fast->v1QueryOrder(['trade_no' => 'MODE-slow']);
        }, $tag . '超时');
        check(microtime(true) - $start < 3.5, $tag . '应在超时后尽快返回');
        check($e !== null && strpos($e->getMessage(), $md5Key) === false, $tag . '网络错误信息不应包含密钥');
        // 连接失败
        $dead = new Client(['base_url' => 'http://127.0.0.1:' . freePort(), 'pid' => 1000, 'key' => $md5Key, 'http' => $http, 'timeout' => 1]);
        throws(GoePayException::class, static function () use ($dead) {
            $dead->v1MerchantInfo();
        }, $tag . '连接失败');
    }
    proc_terminate($proc);
}

echo "PHP " . PHP_VERSION . "：{$checks} 项检查，{$failures} 项失败\n";
exit($failures === 0 ? 0 : 1);
