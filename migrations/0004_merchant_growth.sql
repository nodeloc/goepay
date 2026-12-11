-- 商户增值：站内转账、用户组购买与到期、保证金、邀请返利、实名认证（人工审核）
-- 约定同 0001：金额 BIGINT（分）、费率 INT（万分比）、时间 timestamptz、状态 SMALLINT。
-- 资金规则：merchants.balance 仍然只经 ledger 变更；保证金是独立科目（merchant_deposits.balance + deposit_records），
-- 余额与保证金之间的划转在同一事务内两边各记一笔流水。

-- ---------------------------------------------------------------- 站内转账
-- 商户之间用余额互转。每笔转账对应付款方的「转出」「手续费」两条余额流水与收款方的「转入」一条余额流水，
-- 三条流水的 trade_no 都是 transfer_no。
CREATE TABLE inner_transfers (
    transfer_no TEXT PRIMARY KEY,
    from_id     BIGINT      NOT NULL,                 -- 付款商户
    to_id       BIGINT      NOT NULL,                 -- 收款商户
    amount      BIGINT      NOT NULL CHECK (amount > 0),   -- 收款方到账金额
    fee         BIGINT      NOT NULL DEFAULT 0 CHECK (fee >= 0),  -- 手续费（付款方另付，归平台）
    request_id  TEXT        NOT NULL,                 -- 付款方提交的幂等键
    remark      TEXT        NOT NULL DEFAULT '',
    client_ip   TEXT        NOT NULL DEFAULT '',
    trade_date  DATE        NOT NULL,                 -- 业务日（日累计上限按它统计）
    created_at  timestamptz NOT NULL DEFAULT now(),
    CHECK (from_id <> to_id)
);
CREATE UNIQUE INDEX inner_transfers_request_uq ON inner_transfers (from_id, request_id);
CREATE INDEX inner_transfers_from_idx     ON inner_transfers (from_id, created_at DESC);
CREATE INDEX inner_transfers_to_idx       ON inner_transfers (to_id, created_at DESC);
CREATE INDEX inner_transfers_created_idx  ON inner_transfers (created_at DESC);
CREATE INDEX inner_transfers_from_day_idx ON inner_transfers (from_id, trade_date);

-- ---------------------------------------------------------------- 用户组购买
-- 商户组的售卖配置（没有记录 = 不可购买）。
CREATE TABLE group_plans (
    group_id      BIGINT PRIMARY KEY REFERENCES merchant_groups (id) ON DELETE CASCADE,
    buyable       BOOLEAN     NOT NULL DEFAULT false,
    price         BIGINT      NOT NULL DEFAULT 0 CHECK (price >= 0),          -- 每个周期的价格（分）
    duration_days INT         NOT NULL DEFAULT 30 CHECK (duration_days >= 0), -- 每个周期的天数；0 = 永久
    sort          INT         NOT NULL DEFAULT 0,
    description   TEXT        NOT NULL DEFAULT '',
    updated_at    timestamptz NOT NULL DEFAULT now()
);

-- 商户当前「买来的」用户组及其到期时间（没有记录 = 当前组不是买来的，不会到期）。
CREATE TABLE merchant_group_terms (
    merchant_id       BIGINT PRIMARY KEY REFERENCES merchants (id) ON DELETE CASCADE,
    group_id          BIGINT      NOT NULL,           -- 买来的组；与 merchants.group_id 不一致时本记录作废
    fallback_group_id BIGINT      NOT NULL DEFAULT 0, -- 到期后回落的组（购买前所在的组，通常是默认组 0）
    unit_price        BIGINT      NOT NULL DEFAULT 0, -- 最近一次购买的周期单价（升级折抵用）
    unit_days         INT         NOT NULL DEFAULT 0, -- 最近一次购买的周期天数
    started_at        timestamptz NOT NULL DEFAULT now(),
    expire_at         timestamptz,                    -- NULL = 永久
    updated_at        timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX merchant_group_terms_expire_idx ON merchant_group_terms (expire_at) WHERE expire_at IS NOT NULL;

-- 用户组购买 / 续费 / 更换 / 到期回落记录。
CREATE TABLE group_orders (
    order_no      TEXT PRIMARY KEY,
    merchant_id   BIGINT      NOT NULL,
    kind          SMALLINT    NOT NULL,               -- 1 购买 2 续费 3 更换（升级 / 降级） 4 到期回落
    group_id      BIGINT      NOT NULL,               -- 变更后的组
    group_name    TEXT        NOT NULL DEFAULT '',    -- 组名快照
    from_group_id BIGINT      NOT NULL DEFAULT 0,     -- 变更前的组
    periods       INT         NOT NULL DEFAULT 0,     -- 购买的周期数
    unit_price    BIGINT      NOT NULL DEFAULT 0,
    duration_days INT         NOT NULL DEFAULT 0,
    credit        BIGINT      NOT NULL DEFAULT 0,     -- 更换时原组剩余时长的折抵金额
    amount        BIGINT      NOT NULL DEFAULT 0,     -- 实际从余额扣除的金额
    expire_before timestamptz,                        -- 变更前的到期时间
    expire_after  timestamptz,                        -- 变更后的到期时间；NULL = 永久 / 不适用
    request_id    TEXT        NOT NULL,               -- 幂等键
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX group_orders_request_uq ON group_orders (merchant_id, request_id);
CREATE INDEX group_orders_merchant_idx ON group_orders (merchant_id, created_at DESC);
CREATE INDEX group_orders_created_idx  ON group_orders (created_at DESC);

-- ---------------------------------------------------------------- 保证金
-- 保证金账户：独立于 merchants.balance 的资金科目。balance 只允许由 growth 服务在事务内变更，
-- 每次变更都对应一行 deposit_records（含前后余额，可独立对账）。
CREATE TABLE merchant_deposits (
    merchant_id BIGINT PRIMARY KEY,
    required    BIGINT CHECK (required >= 0),         -- 应缴额度；NULL = 使用系统默认额度
    balance     BIGINT      NOT NULL DEFAULT 0 CHECK (balance >= 0),  -- 已缴保证金
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE deposit_records (
    id             BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id    BIGINT      NOT NULL,
    direction      SMALLINT    NOT NULL,              -- 1 增加 2 减少
    amount         BIGINT      NOT NULL CHECK (amount > 0),
    balance_before BIGINT      NOT NULL,
    balance_after  BIGINT      NOT NULL,
    biz_type       TEXT        NOT NULL,              -- order_hold / pay_in / refund / offset / penalty
    trade_no       TEXT        NOT NULL DEFAULT '',   -- 关联订单号（order_hold）
    request_id     TEXT        NOT NULL DEFAULT '',   -- 幂等键（主动缴纳、后台操作）
    remark         TEXT        NOT NULL DEFAULT '',
    operator       TEXT        NOT NULL DEFAULT '',   -- 操作人（管理员用户名 / system / merchant）
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX deposit_records_merchant_idx ON deposit_records (merchant_id, id DESC);
CREATE UNIQUE INDEX deposit_records_request_uq ON deposit_records (merchant_id, request_id) WHERE request_id <> '';
CREATE UNIQUE INDEX deposit_records_hold_uq ON deposit_records (trade_no) WHERE biz_type = 'order_hold';

-- ---------------------------------------------------------------- 邀请返利
-- 邀请关系以 merchants.parent_id 为准；下面的表补充推广码、绑定时间与累计返利。
CREATE INDEX merchants_parent_idx ON merchants (parent_id) WHERE parent_id <> 0;

-- 一次性注册邀请码的归属商户（0 = 平台发放）：用它注册的新商户，邀请人即归属商户。
ALTER TABLE invite_codes ADD COLUMN owner_id BIGINT NOT NULL DEFAULT 0;
CREATE INDEX invite_codes_owner_idx ON invite_codes (owner_id, id DESC) WHERE owner_id <> 0;

-- 商户的长期推广码（邀请链接里的 ref 参数），首次查看邀请页时生成。
CREATE TABLE referral_codes (
    merchant_id BIGINT PRIMARY KEY REFERENCES merchants (id) ON DELETE CASCADE,
    code        TEXT        NOT NULL UNIQUE,
    created_at  timestamptz NOT NULL DEFAULT now()
);

-- 邀请关系的附加信息（每个被邀请商户一行）。
CREATE TABLE invite_relations (
    invitee_id   BIGINT PRIMARY KEY,
    inviter_id   BIGINT      NOT NULL,
    source       SMALLINT    NOT NULL DEFAULT 0,      -- 0 历史数据 1 邀请链接 2 邀请码 3 后台指定
    bound_at     timestamptz NOT NULL DEFAULT now(),  -- 返利有效期从这里起算
    rebate_total BIGINT      NOT NULL DEFAULT 0       -- 该被邀请商户累计产生的返利净额（封顶用）
);
CREATE INDEX invite_relations_inviter_idx ON invite_relations (inviter_id, invitee_id);

-- 返利明细（同时是入账 outbox）：入账事务内写入「待入账」，由后台任务给邀请人记账。
CREATE TABLE invite_rebates (
    id               BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    inviter_id       BIGINT      NOT NULL,
    invitee_id       BIGINT      NOT NULL,
    kind             SMALLINT    NOT NULL DEFAULT 1,  -- 1 订单返利 2 用户组购买返利
    trade_no         TEXT        NOT NULL,            -- 订单号 / 用户组购买单号
    order_amount     BIGINT      NOT NULL DEFAULT 0,  -- 订单实付金额（按退款比例冲回时的分母）
    base_amount      BIGINT      NOT NULL DEFAULT 0,  -- 返利基数
    rate_bp          INT         NOT NULL DEFAULT 0,
    amount           BIGINT      NOT NULL CHECK (amount > 0),  -- 返利金额
    refunded_base    BIGINT      NOT NULL DEFAULT 0,  -- 已处理的订单退款金额累计
    reversed         BIGINT      NOT NULL DEFAULT 0,  -- 因退款应冲回的累计金额
    reversed_applied BIGINT      NOT NULL DEFAULT 0,  -- 已体现在邀请人余额上的冲回金额
    status           SMALLINT    NOT NULL DEFAULT 0,  -- 0 待入账 1 已入账 2 已取消
    settle_at        timestamptz NOT NULL,            -- 最早入账时间
    settled_at       timestamptz,
    remark           TEXT        NOT NULL DEFAULT '',
    created_at       timestamptz NOT NULL DEFAULT now(),
    CHECK (reversed >= 0 AND reversed <= amount AND reversed_applied >= 0 AND reversed_applied <= reversed)
);
CREATE UNIQUE INDEX invite_rebates_trade_uq ON invite_rebates (kind, trade_no);
CREATE INDEX invite_rebates_inviter_idx ON invite_rebates (inviter_id, id DESC);
CREATE INDEX invite_rebates_invitee_idx ON invite_rebates (invitee_id, id DESC);
CREATE INDEX invite_rebates_due_idx     ON invite_rebates (settle_at) WHERE status = 0;
CREATE INDEX invite_rebates_claw_idx    ON invite_rebates (id) WHERE status = 1 AND reversed > reversed_applied;

-- ---------------------------------------------------------------- 实名认证
-- 实名申请。证件号 / 统一社会信用代码密文存储，另存遮挡值（展示）与带密钥的散列（查重）。
CREATE TABLE realname_applications (
    id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id  BIGINT      NOT NULL REFERENCES merchants (id) ON DELETE CASCADE,
    kind         SMALLINT    NOT NULL,                -- 1 个人 2 企业 9 后台豁免
    name         TEXT        NOT NULL DEFAULT '',     -- 姓名（企业为法定代表人 / 经办人）
    id_type      SMALLINT    NOT NULL DEFAULT 1,      -- 1 居民身份证 2 护照 3 其它证件
    id_no        TEXT        NOT NULL DEFAULT '',     -- 密文
    id_no_mask   TEXT        NOT NULL DEFAULT '',
    id_no_hash   TEXT        NOT NULL DEFAULT '',
    corp_name    TEXT        NOT NULL DEFAULT '',     -- 企业名称
    corp_no      TEXT        NOT NULL DEFAULT '',     -- 密文：统一社会信用代码
    corp_no_mask TEXT        NOT NULL DEFAULT '',
    corp_no_hash TEXT        NOT NULL DEFAULT '',
    status       SMALLINT    NOT NULL DEFAULT 0,      -- 0 待审核 1 已通过 2 已驳回 3 已撤回 4 已失效（被新的认证替代或被后台撤销）
    reason       TEXT        NOT NULL DEFAULT '',     -- 驳回 / 撤销 / 豁免原因
    reviewer     TEXT        NOT NULL DEFAULT '',
    reviewed_at  timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX realname_pending_uq  ON realname_applications (merchant_id) WHERE status = 0;
CREATE UNIQUE INDEX realname_approved_uq ON realname_applications (merchant_id) WHERE status = 1;
CREATE INDEX realname_merchant_idx ON realname_applications (merchant_id, id DESC);
CREATE INDEX realname_status_idx   ON realname_applications (status, id DESC);
CREATE INDEX realname_idno_idx     ON realname_applications (id_no_hash) WHERE id_no_hash <> '';

-- ---------------------------------------------------------------- 功能门禁
-- 记录「被系统规则关掉的商户开关」（未实名 / 保证金未缴足）：只有这里有记录的开关，条件解除后才会被自动恢复，
-- 管理员手动关闭的开关不受影响。kind：1 收款（pay_status） 2 结算（settle_status） 3 代付（transfer_enabled）。
CREATE TABLE merchant_gates (
    merchant_id BIGINT      NOT NULL REFERENCES merchants (id) ON DELETE CASCADE,
    kind        SMALLINT    NOT NULL,
    reason      TEXT        NOT NULL,                 -- realname / deposit / realname,deposit
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (merchant_id, kind)
);
