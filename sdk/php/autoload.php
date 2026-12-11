<?php
// 不使用 Composer 时的加载入口：require '/path/to/sdk/php/autoload.php';

spl_autoload_register(static function (string $class): void {
    $prefix = 'GoePay\\';
    if (strncmp($class, $prefix, strlen($prefix)) !== 0) {
        return;
    }
    $file = __DIR__ . '/src/' . str_replace('\\', '/', substr($class, strlen($prefix))) . '.php';
    if (is_file($file)) {
        require $file;
    }
});
