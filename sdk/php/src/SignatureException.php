<?php

declare(strict_types=1);

namespace GoePay;

/**
 * 平台响应的签名校验失败（或时间戳超出允许范围）。不要信任这份响应。
 */
class SignatureException extends GoePayException
{
}
