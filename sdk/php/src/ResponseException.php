<?php

declare(strict_types=1);

namespace GoePay;

/**
 * 响应不是预期的 JSON（网关错误页、被截断等）。结果未知：下单、退款、转账请用原单号重试或查询。
 */
class ResponseException extends GoePayException
{
    /** @var int */
    private $httpStatus;
    /** @var string 响应体开头的一小段，便于排查 */
    private $body;

    public function __construct(string $message, int $httpStatus, string $body)
    {
        parent::__construct($message);
        $this->httpStatus = $httpStatus;
        $this->body = $body;
    }

    public function getHttpStatus(): int
    {
        return $this->httpStatus;
    }

    public function getBody(): string
    {
        return $this->body;
    }
}
