<?php
// 最小的商户站点示例：下单 + 接收支付结果通知。用 PHP 内置服务器运行，只需要 openssl 扩展。
//
//   GOEPAY_BASE_URL=https://pay.example.com/ GOEPAY_PID=1000 \
//   GOEPAY_PRIVATE_KEY=<商户私钥 Base64> GOEPAY_PLATFORM_PUBLIC_KEY=<平台公钥 Base64> \
//   GOEPAY_KEY=<MD5 密钥，可选，仅 V1 接口需要> \
//   SHOP_PUBLIC_URL=https://shop.example.com \
//   php -S 127.0.0.1:8080 examples/server.php
//
//   GET /create?api=v2&money=1.00   服务端下单，返回支付参数（JSON）；api=v1 走 mapi.php
//   GET /submit?api=v2&money=1.00   跳转到平台收银台（页面跳转支付）
//   GET /notify                     异步通知：验签 → 核对 → 幂等入账 → 输出 success
//   GET /return                     同步跳转：验签后展示结果（不作为发货依据）
//   GET /orders                     查看本示例保存的订单
//
// 订单保存在临时目录的一个 JSON 文件里（SHOP_ORDER_FILE 可改路径）——真实系统请换成数据库，
// 并用事务或唯一约束保证「只发货一次」。

declare(strict_types=1);

require __DIR__ . '/../autoload.php';

use GoePay\ApiException;
use GoePay\Client;

function env(string $name, string $default = ''): string
{
    $v = getenv($name);
    return is_string($v) && $v !== '' ? $v : $default;
}

/**
 * 在文件锁内读改写订单表；$fn 接收订单数组（按引用），返回值原样返回。
 */
function withOrders(callable $fn)
{
    $file = env('SHOP_ORDER_FILE', sys_get_temp_dir() . '/goepay-example-orders.json');
    $fp = fopen($file, 'c+');
    if ($fp === false) {
        throw new RuntimeException('无法打开订单文件');
    }
    flock($fp, LOCK_EX);
    $orders = json_decode((string) stream_get_contents($fp), true);
    if (!is_array($orders)) {
        $orders = [];
    }
    $result = $fn($orders);
    ftruncate($fp, 0);
    rewind($fp);
    fwrite($fp, (string) json_encode($orders, JSON_UNESCAPED_UNICODE));
    flock($fp, LOCK_UN);
    fclose($fp);
    return $result;
}

function send(int $status, string $body, string $type = 'text/plain; charset=utf-8'): void
{
    http_response_code($status);
    header('Content-Type: ' . $type);
    echo $body;
}

$client = new Client([
    'base_url' => env('GOEPAY_BASE_URL', 'https://pay.example.com/'),
    'pid' => env('GOEPAY_PID', '1000'),
    'key' => env('GOEPAY_KEY'),
    'private_key' => env('GOEPAY_PRIVATE_KEY'),
    'platform_public_key' => env('GOEPAY_PLATFORM_PUBLIC_KEY'),
]);
$publicUrl = rtrim(env('SHOP_PUBLIC_URL', 'http://' . ($_SERVER['HTTP_HOST'] ?? '127.0.0.1:8080')), '/');

$path = (string) parse_url($_SERVER['REQUEST_URI'], PHP_URL_PATH);
$api = ($_GET['api'] ?? '') === 'v1' ? 'v1' : 'v2';
$money = isset($_GET['money']) && is_string($_GET['money']) && $_GET['money'] !== '' ? $_GET['money'] : '1.00';

$newOrder = static function () use ($api, $money, $publicUrl): array {
    $outTradeNo = 'DEMO' . date('YmdHis') . bin2hex(random_bytes(4));
    withOrders(static function (array &$orders) use ($outTradeNo, $api, $money) {
        $orders[$outTradeNo] = ['money' => $money, 'api' => $api, 'paid' => false];
    });
    return [
        'type' => 'alipay',
        'out_trade_no' => $outTradeNo,
        'notify_url' => $publicUrl . '/notify',
        'return_url' => $publicUrl . '/return',
        'name' => '示例商品',
        'money' => $money, // 金额始终是字符串
    ];
};

try {
    if ($path === '/create') {
        $order = $newOrder() + ['clientip' => (string) ($_SERVER['REMOTE_ADDR'] ?? '127.0.0.1')];
        $result = $api === 'v1' ? $client->v1Create($order) : $client->create($order + ['method' => 'web', 'device' => 'pc']);
        withOrders(static function (array &$orders) use ($order, $result) {
            $orders[$order['out_trade_no']]['trade_no'] = $result['trade_no'] ?? '';
        });
        send(200, (string) json_encode(['out_trade_no' => $order['out_trade_no'], 'result' => $result], JSON_UNESCAPED_UNICODE | JSON_UNESCAPED_SLASHES), 'application/json; charset=utf-8');
    } elseif ($path === '/submit') {
        $order = $newOrder();
        header('Location: ' . ($api === 'v1' ? $client->v1SubmitUrl($order) : $client->submitUrl($order)), true, 302);
    } elseif ($path === '/notify') {
        // 1. 验签：传入收到的全部参数
        if (!$client->verifyNotify($_GET)) {
            send(400, 'fail');
            return;
        }
        // 2. 只有 TRADE_SUCCESS 表示支付成功
        if (($_GET['trade_status'] ?? '') !== 'TRADE_SUCCESS') {
            send(200, Client::NOTIFY_SUCCESS);
            return;
        }
        $ok = withOrders(static function (array &$orders): bool {
            $no = (string) ($_GET['out_trade_no'] ?? '');
            // 3. 核对订单与金额（字符串比较，不做浮点运算）
            if (!isset($orders[$no]) || $orders[$no]['money'] !== ($_GET['money'] ?? null)) {
                return false;
            }
            // 4. 幂等：同一笔订单的通知可能到达多次
            if (!$orders[$no]['paid']) {
                $orders[$no]['paid'] = true;
                $orders[$no]['trade_no'] = (string) ($_GET['trade_no'] ?? '');
                error_log('订单 ' . $no . ' 已支付，平台订单号 ' . $orders[$no]['trade_no']);
            }
            return true;
        });
        // 5. 原样输出 success
        $ok ? send(200, Client::NOTIFY_SUCCESS) : send(400, 'fail');
    } elseif ($path === '/return') {
        if (!$client->verifyNotify($_GET)) {
            send(400, '验签失败');
            return;
        }
        $paid = withOrders(static function (array &$orders): bool {
            $no = (string) ($_GET['out_trade_no'] ?? '');
            return isset($orders[$no]) && $orders[$no]['paid'];
        });
        send(200, $paid ? '支付成功' : '支付结果确认中，请稍后刷新');
    } elseif ($path === '/orders') {
        send(200, (string) json_encode(withOrders(static function (array &$orders): array {
            return $orders;
        }), JSON_UNESCAPED_UNICODE | JSON_FORCE_OBJECT), 'application/json; charset=utf-8');
    } elseif ($path === '/') {
        send(200, '<a href="/submit?api=v2">去收银台支付 1.00 元（V2）</a> · <a href="/create?api=v2">API 下单（V2）</a> · <a href="/orders">订单</a>', 'text/html; charset=utf-8');
    } else {
        send(404, 'not found');
    }
} catch (ApiException $e) {
    send(502, '平台返回失败：' . $e->getMsg() . '（code=' . $e->getApiCode() . '）');
} catch (Throwable $e) {
    error_log(get_class($e) . ': ' . $e->getMessage());
    send(500, '内部错误');
}
