<?php

declare(strict_types=1);

namespace GoePay;

/**
 * SDK 抛出的全部异常的基类（配置错误、参数错误、网络错误也直接用它）。
 */
class GoePayException extends \RuntimeException
{
}
