<?php

declare(strict_types=1);

namespace GoePay;

/**
 * 平台明确返回了失败：code 不是成功码。getMsg() 可直接展示，但不要拿它的文字做程序判断。
 */
class ApiException extends GoePayException
{
    /** @var int 协议错误码（负数） */
    private $apiCode;
    /** @var string 平台返回的提示 */
    private $msg;
    /** @var int HTTP 状态码（限速时为 429） */
    private $httpStatus;
    /** @var int|null 响应头 Retry-After 的秒数，没有则为 null */
    private $retryAfter;
    /** @var array 完整的响应 */
    private $response;

    public function __construct(int $apiCode, string $msg, int $httpStatus, ?int $retryAfter, array $response)
    {
        parent::__construct('GoePay 接口返回失败（code=' . $apiCode . '）：' . $msg, $apiCode);
        $this->apiCode = $apiCode;
        $this->msg = $msg;
        $this->httpStatus = $httpStatus;
        $this->retryAfter = $retryAfter;
        $this->response = $response;
    }

    public function getApiCode(): int
    {
        return $this->apiCode;
    }

    public function getMsg(): string
    {
        return $this->msg;
    }

    public function getHttpStatus(): int
    {
        return $this->httpStatus;
    }

    public function getRetryAfter(): ?int
    {
        return $this->retryAfter;
    }

    public function getResponse(): array
    {
        return $this->response;
    }
}
