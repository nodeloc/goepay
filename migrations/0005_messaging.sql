-- 账户与触达：短信验证码、消息通知、第三方快捷登录
-- 约定同 0001：时间 timestamptz、状态 SMALLINT；密钥类内容（通知接收地址里的 Token / 密钥）存密文，由 internal/secret 加解密。

-- ---------------------------------------------------------------- 短信
-- 短信发送记录。手机号只保存遮挡后的展示值与带密钥的散列（按号码精确检索用），不保存明文，也不保存验证码。
CREATE TABLE sms_logs (
    id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    provider    TEXT        NOT NULL,                 -- 服务商：aliyun / tencent / smsbao ...
    scene       TEXT        NOT NULL,                 -- register / login / reset / bind / test
    phone_mask  TEXT        NOT NULL,                 -- 138****0001
    phone_hash  TEXT        NOT NULL,                 -- HMAC(手机号) 截断值
    template_id TEXT        NOT NULL DEFAULT '',
    merchant_id BIGINT      NOT NULL DEFAULT 0,       -- 已登录商户发起时记录；0 = 未登录
    status      SMALLINT    NOT NULL,                 -- 1 成功 2 失败
    error       TEXT        NOT NULL DEFAULT '',
    request_id  TEXT        NOT NULL DEFAULT '',      -- 服务商返回的流水号
    ip          TEXT        NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX sms_logs_phone_idx   ON sms_logs (phone_hash, id DESC);
CREATE INDEX sms_logs_created_idx ON sms_logs (created_at);

-- ---------------------------------------------------------------- 已验证的身份
-- 商户已验证的外部身份：第三方账号（wechat / alipay）与已通过短信验证的手机号（phone）。
--   * 第三方账号：open_id 为该应用下的用户标识（微信 openid、支付宝 user_id / open_id），app_id 为取得它的应用；
--   * 手机号：provider = 'phone'，app_id 为空，open_id 为手机号。只有与 merchants.phone 一致的记录才算「已验证」，
--     因此通过其它途径改了手机号（资料修改、后台编辑）后，短信登录 / 短信找回密码自动失效，直到重新验证。
CREATE TABLE merchant_identities (
    id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id BIGINT      NOT NULL REFERENCES merchants (id) ON DELETE CASCADE,
    provider    TEXT        NOT NULL,                 -- wechat / alipay / phone
    app_id      TEXT        NOT NULL DEFAULT '',
    open_id     TEXT        NOT NULL,
    nickname    TEXT        NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (provider, app_id, open_id),               -- 一个外部身份只能绑定一个商户
    UNIQUE (merchant_id, provider)                    -- 一个商户每种身份只绑定一个
);

-- ---------------------------------------------------------------- 消息通知
-- 通知接收地址（渠道实例）。merchant_id = 0 为平台级（发给管理员）。
CREATE TABLE notice_receivers (
    id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id BIGINT      NOT NULL DEFAULT 0,
    kind        TEXT        NOT NULL,                 -- email / wecom / dingtalk / telegram / webhook
    name        TEXT        NOT NULL,
    config      TEXT        NOT NULL DEFAULT '',      -- 密文 JSON：地址、Token、签名密钥
    hint        TEXT        NOT NULL DEFAULT '',      -- 遮挡后的地址摘要（仅展示）
    status      SMALLINT    NOT NULL DEFAULT 1,       -- 0 停用 1 启用
    last_at     timestamptz,                          -- 最近一次投递时间
    last_error  TEXT        NOT NULL DEFAULT '',      -- 最近一次投递的失败原因；成功为空
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX notice_receivers_merchant_idx ON notice_receivers (merchant_id, id);

-- 订阅：某个主体（商户或平台）对某个事件启用了哪些接收地址，以及事件参数（金额门槛、余额阈值等）。
CREATE TABLE notice_subscriptions (
    merchant_id  BIGINT      NOT NULL DEFAULT 0,      -- 0 = 平台
    event        TEXT        NOT NULL,
    receiver_ids BIGINT[]    NOT NULL DEFAULT '{}',
    params       JSONB       NOT NULL DEFAULT '{}',
    enabled      BOOLEAN     NOT NULL DEFAULT true,
    updated_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (merchant_id, event)
);
CREATE INDEX notice_subscriptions_event_idx ON notice_subscriptions (event) WHERE enabled;

-- 后台自定义的消息模板；没有记录的事件使用内置默认模板。
CREATE TABLE notice_templates (
    event      TEXT PRIMARY KEY,
    title      TEXT        NOT NULL,
    content    TEXT        NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- 事件 outbox：业务事实先落这里（支付成功在入账事务内写入，其余由采集任务写入），再由后台任务分发成投递任务。
CREATE TABLE notice_events (
    id            BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event         TEXT        NOT NULL,               -- 采集到的事件种类
    merchant_id   BIGINT      NOT NULL DEFAULT 0,     -- 事件所属商户；0 = 与商户无关
    dedupe_key    TEXT        NOT NULL UNIQUE,        -- 幂等键：同一业务事实只产生一个事件
    payload       JSONB       NOT NULL DEFAULT '{}',  -- 模板变量
    status        SMALLINT    NOT NULL DEFAULT 0,     -- 0 待分发 1 已分发
    created_at    timestamptz NOT NULL DEFAULT now(),
    dispatched_at timestamptz
);
CREATE INDEX notice_events_pending_idx ON notice_events (id) WHERE status = 0;
CREATE INDEX notice_events_created_idx ON notice_events (created_at);

-- 投递任务与投递记录：一个事件 × 一个接收地址一行。
CREATE TABLE notice_deliveries (
    id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id    BIGINT      NOT NULL DEFAULT 0,       -- notice_events.id；0 = 测试发送
    event       TEXT        NOT NULL,                 -- 订阅事件（模板）种类
    merchant_id BIGINT      NOT NULL DEFAULT 0,       -- 接收方：0 = 平台
    receiver_id BIGINT      NOT NULL,
    kind        TEXT        NOT NULL,
    title       TEXT        NOT NULL DEFAULT '',
    content     TEXT        NOT NULL DEFAULT '',      -- 分发时按模板渲染好的正文
    payload     JSONB       NOT NULL DEFAULT '{}',    -- 结构化数据（通用 Webhook 用）
    status      SMALLINT    NOT NULL DEFAULT 0,       -- 0 待投递 1 成功 2 放弃
    attempts    INT         NOT NULL DEFAULT 0,
    next_at     timestamptz NOT NULL DEFAULT now(),
    last_at     timestamptz,
    last_error  TEXT        NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX notice_deliveries_event_uq ON notice_deliveries (event_id, event, receiver_id) WHERE event_id > 0;
CREATE INDEX notice_deliveries_due_idx      ON notice_deliveries (next_at) WHERE status = 0;
CREATE INDEX notice_deliveries_merchant_idx ON notice_deliveries (merchant_id, id DESC);
CREATE INDEX notice_deliveries_created_idx  ON notice_deliveries (created_at);

-- 采集任务的游标与去抖状态（如「余额预警已发出」）。
CREATE TABLE notice_state (
    k          TEXT PRIMARY KEY,
    v          TEXT        NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- 采集任务按「最近完成」扫描结算、退款、代付的结果，补上对应的部分索引（只读扫描，不改变这些表的行为）。
CREATE INDEX IF NOT EXISTS settlements_finished_idx ON settlements (finished_at) WHERE finished_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS refunds_finished_idx     ON refunds (finished_at) WHERE finished_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS transfers_done_idx       ON transfers (created_at) WHERE status <> 0;
CREATE INDEX IF NOT EXISTS realname_reviewed_idx    ON realname_applications (reviewed_at) WHERE reviewed_at IS NOT NULL;
