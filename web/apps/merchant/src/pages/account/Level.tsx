import {
  Alert,
  Button,
  Card,
  Descriptions,
  FormField,
  IconButton,
  Money,
  Pagination,
  Segmented,
  Select,
  Skeleton,
  Table,
  TableTools,
  Tag,
  TextLink,
  TwoLine,
  errorMessage,
  formatCount,
  formatMoney,
  formatRate,
  formatTime,
  toast,
  useApi,
  useList,
  usePageMeta,
  useSession,
  type Column,
} from '@goepay/ui';
import { useState } from 'react';
import { Async } from '../../components/Async';
import { SensitiveDialog } from '../../components/SensitiveDialog';
import { CODE, compareAmount, isCode, isZeroAmount, newRequestId } from '../../lib/format';
import { useBalance, useGet, useInvalidate } from '../../lib/query';
import type { GroupOrder, GroupOverview, GroupPlan, GroupQuote } from '../../types';

const T = {
  title: '会员等级',
  crumbs: ['账户设置', '会员等级'],
  current: '当前等级',
  purchased: '已购买',
  assigned: '平台指定',
  expireAt: '到期时间',
  forever: '永久有效',
  noExpire: '不会到期',
  daysLeft: (n: number) => (n > 0 ? `剩余 ${n} 天` : '今天到期'),
  expireNote: '到期后自动回到购买前所在的等级，费率随之恢复。',
  closed: '平台暂未开放会员等级购买。',
  plans: '可购买的等级',
  plansSub: '购买后费率立即按新等级生效；费用从可用余额扣除',
  noPlans: '暂时没有可购买的等级',
  per: (days: number) => (days === 0 ? '永久' : `${days} 天`),
  priceUnit: (p: string, d: string) => `${p} / ${d}`,
  fee: (name: string, r: string) => `${name}手续费 ${r}`,
  currentTag: '当前',
  // 购买
  buyTitle: (kind: string, name: string) => `${kind}「${name}」`,
  periods: '购买周期',
  periodOpt: (n: number, days: number) => (days === 0 ? `${n} 份（永久）` : `${n} 个周期（${n * days} 天）`),
  quoteKind: '类型',
  unitPrice: '单价',
  total: '合计',
  credit: '原等级剩余时长折抵',
  amount: '实付（从余额扣除）',
  expireBefore: '当前到期',
  expireAfter: '购买后到期',
  balance: '可用余额',
  insufficient: '可用余额不足',
  recharge: '去充值',
  switchNote: '更换等级时新等级从现在起算，原等级的剩余时长按原价折算抵扣（不找零）。',
  submit: '确认支付',
  done: (kind: string, name: string) => `${kind}成功，当前等级：${name}`,
  replayed: '该笔购买已提交过，以下是第一次提交的结果',
  conflict: '请求编号冲突，已为你生成新的编号，请重新确认后提交',
  // 记录
  orders: '购买记录',
  kindLabel: '类型',
  all: '全部',
  kinds: ['', '购买', '续费', '更换', '到期回落'],
  refresh: '刷新',
  count: (n: string) => `共 ${n} 条`,
  colTime: '时间',
  colKind: '类型',
  colGroup: '等级',
  colPeriods: '周期',
  colAmount: '实付',
  colCredit: '折抵',
  colExpire: '到期时间',
  colOrder: '单号',
  caption: '会员等级购买记录',
  empty: '暂无购买记录',
};

const FILTERS = { kind: '' };

/** 会员等级（13.2 用户组购买）：当前等级与到期、可购买的等级、购买 / 续费 / 更换、购买记录。 */
export default function Level() {
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const q = useGet<GroupOverview>('/group');
  const [buy, setBuy] = useState<GroupPlan | null>(null);

  return (
    <>
      {q.isError ? (
        <Alert tone="danger" action={<Button size="sm" onClick={() => void q.refetch()}>{T.refresh}</Button>}>
          {errorMessage(q.error)}
        </Alert>
      ) : (
        <>
          {q.data && !q.data.open && <Alert tone="info">{T.closed}</Alert>}
          <CurrentCard ov={q.data} />
          {(!q.data || q.data.open) && (
            <Card title={T.plans} sub={T.plansSub}>
              {!q.data ? (
                <Skeleton height={160} />
              ) : q.data.plans.length === 0 ? (
                <p className="mc-hint">{T.noPlans}</p>
              ) : (
                <div className="mc-grid-3">
                  {q.data.plans.map((p) => (
                    <PlanCard key={p.group_id} plan={p} onBuy={() => setBuy(p)} />
                  ))}
                </div>
              )}
            </Card>
          )}
        </>
      )}
      <Orders />
      {buy && q.data && <BuyDialog plan={buy} maxPeriods={q.data.max_periods} onClose={() => setBuy(null)} />}
    </>
  );
}

function CurrentCard({ ov }: { ov: GroupOverview | undefined }) {
  const c = ov?.current;
  // 剩余天数以页面打开时为准
  const [now] = useState(() => Date.now());
  const days = c?.expire_at ? Math.ceil((new Date(c.expire_at).getTime() - now) / 86_400_000) : null;
  return (
    <Card title={T.current}>
      {!c ? (
        <Skeleton height={48} />
      ) : (
        <div className="mc-level-current">
          <div className="mc-kv-text">
            <span className="mc-level-name">
              {c.name}
              <Tag tone={c.purchased ? 'success' : 'neutral'}>{c.purchased ? T.purchased : T.assigned}</Tag>
            </span>
            <span className="mc-kv-desc">
              {T.expireAt}：{c.purchased ? (c.expire_at ? `${formatTime(c.expire_at)}（${T.daysLeft(days ?? 0)}）` : T.forever) : T.noExpire}
            </span>
          </div>
          {c.purchased && c.expire_at && <p className="mc-hint">{T.expireNote}</p>}
        </div>
      )}
    </Card>
  );
}

/** 商户分成比例 → 手续费（100% − 分成），字符串运算避免浮点。 */
function feeOf(rateBP: string): string {
  const m = /^(\d+)(?:\.(\d{0,2}))?/.exec(rateBP);
  if (!m) return rateBP;
  const c = 10000 - (Number(m[1]) * 100 + Number((m[2] ?? '').padEnd(2, '0')));
  return `${Math.floor(c / 100)}.${String(c % 100).padStart(2, '0')}`;
}

function PlanCard({ plan, onBuy }: { plan: GroupPlan; onBuy: () => void }) {
  const q = plan.quote;
  return (
    <div className={`mc-plan${plan.current ? ' mc-plan--current' : ''}`}>
      <div className="mc-plan-head">
        <strong>{plan.name}</strong>
        {plan.current && <Tag tone="info">{T.currentTag}</Tag>}
      </div>
      <div className="mc-plan-price">
        <Money value={plan.price} accent />
        <span>/ {T.per(plan.duration_days)}</span>
      </div>
      {plan.rates && plan.rates.length > 0 && (
        <ul className="mc-plain-list mc-plan-rates">
          {plan.rates.map((r) => (
            <li key={r.pay_type}>{T.fee(r.show_name, formatRate(feeOf(r.rate_bp)))}</li>
          ))}
        </ul>
      )}
      {plan.description && <p className="mc-plan-desc">{plan.description}</p>}
      <div className="mc-plan-foot">
        {q ? (
          <Button variant={plan.current ? 'default' : 'primary'} block onClick={onBuy}>
            {q.kind_name}
          </Button>
        ) : (
          <span className="mc-hint">{plan.unavailable}</span>
        )}
      </div>
    </div>
  );
}

function BuyDialog({ plan, maxPeriods, onClose }: { plan: GroupPlan; maxPeriods: number; onClose: () => void }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { refresh } = useSession();
  const balance = useBalance();
  const [periods, setPeriods] = useState(1);
  const [requestId, setRequestId] = useState(newRequestId);
  const quoteQ = useGet<GroupQuote>('/group/quote', { group_id: plan.group_id, periods });
  const quote = quoteQ.data;
  const insufficient = quote && balance !== undefined ? compareAmount(quote.amount, balance) > 0 : false;
  const kind = quote?.kind_name ?? plan.quote?.kind_name ?? '';

  const submit = async (password: string) => {
    let o: GroupOrder;
    try {
      o = await api.post<GroupOrder>('/group/buy', { group_id: plan.group_id, periods, request_id: requestId, password });
    } catch (err) {
      if (isCode(err, CODE.requestConflict)) {
        setRequestId(newRequestId());
        throw new Error(T.conflict, { cause: err });
      }
      throw err;
    }
    if (o.replayed) toast.info(T.replayed);
    else toast.success(T.done(o.kind_name, o.group_name));
    invalidate('/group', '/account', '/balance-records', '/overview', '/developer', '/inner-transfer', '/deposit');
    void refresh();
    onClose();
  };

  const options = Array.from({ length: Math.max(1, plan.duration_days === 0 ? 1 : maxPeriods) }, (_, i) => ({ value: i + 1, label: T.periodOpt(i + 1, plan.duration_days) }));

  return (
    <SensitiveDialog open onClose={onClose} title={T.buyTitle(kind, plan.name)} confirmText={T.submit} width={520} validate={() => !!quote && !insufficient} onSubmit={submit}>
      <FormField label={T.periods} required>
        <Select<number> options={options} value={periods} onChange={setPeriods} />
      </FormField>
      <Async query={quoteQ} loading={<Skeleton height={140} />}>
        {(qt) => (
          <Descriptions
            items={[
              { label: T.quoteKind, value: <Tag tone={qt.kind === 3 ? 'warning' : 'info'}>{qt.kind_name}</Tag> },
              { label: T.unitPrice, value: `${formatMoney(qt.unit_price)} × ${qt.periods}` },
              { label: T.total, value: formatMoney(qt.total) },
              { label: T.credit, value: formatMoney(qt.credit), hidden: isZeroAmount(qt.credit) },
              { label: T.amount, value: <Money value={qt.amount} accent /> },
              { label: T.expireBefore, value: formatTime(qt.expire_before), hidden: !qt.expire_before },
              { label: T.expireAfter, value: qt.expire_after ? formatTime(qt.expire_after) : T.forever },
              { label: T.balance, value: <span className={insufficient ? 'mc-tone-danger' : undefined}>{formatMoney(balance)}</span> },
            ]}
          />
        )}
      </Async>
      {quote?.kind === 3 && <p className="mc-hint">{T.switchNote}</p>}
      {insufficient && (
        <Alert tone="warning" action={<TextLink to="/recharge">{T.recharge}</TextLink>}>
          {T.insufficient}
        </Alert>
      )}
    </SensitiveDialog>
  );
}

function Orders() {
  const list = useList<GroupOrder, typeof FILTERS>('/group/orders', { filters: FILTERS, prefix: 'o_', pageSize: 10 });
  const columns: Column<GroupOrder>[] = [
    { key: 'created_at', title: T.colTime, subTitle: T.colOrder, render: (r) => <TwoLine top={formatTime(r.created_at)} bottom={<span className="pa-mono">{r.order_no}</span>} /> },
    { key: 'kind', title: T.colKind, render: (r) => <Tag tone={r.kind === 4 ? 'neutral' : r.kind === 3 ? 'warning' : 'info'}>{r.kind_name}</Tag> },
    { key: 'group', title: T.colGroup, render: (r) => r.group_name || r.group_id },
    { key: 'periods', title: T.colPeriods, render: (r) => (r.kind === 4 ? '-' : `${r.periods} × ${T.per(r.duration_days)}`) },
    { key: 'amount', title: T.colAmount, subTitle: T.colCredit, align: 'right', render: (r) => <TwoLine top={<Money value={r.amount} />} bottom={isZeroAmount(r.credit) ? '-' : formatMoney(r.credit)} /> },
    { key: 'expire_after', title: T.colExpire, render: (r) => (r.kind === 4 ? '-' : r.expire_after ? formatTime(r.expire_after) : T.forever) },
  ];
  return (
    <Card
      title={T.orders}
      tools={
        <Segmented
          aria-label={T.kindLabel}
          value={list.filters.kind}
          onChange={(v) => list.setFilters({ kind: v })}
          options={T.kinds.map((k, i) => ({ value: i === 0 ? '' : String(i), label: k || T.all }))}
        />
      }
    >
      <TableTools extra={<IconButton icon="refresh" size="sm" label={T.refresh} onClick={list.refetch} />}>
        <span className="mc-summary">{!list.loading && !list.error && T.count(formatCount(list.total))}</span>
      </TableTools>
      <Table caption={T.caption} columns={columns} rowKey="order_no" empty={T.empty} skeletonRows={3} {...list.tableProps} />
      <Pagination {...list.pagerProps} pageSizeOptions={[10, 20, 50]} />
    </Card>
  );
}
