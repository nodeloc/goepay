import { Alert, ApiError, Button, Can, Card, Descriptions, Money, StatusBadge, Table, TextLink, errorMessage, formatMoney, formatTime, maskAccount, maskName, toast, useApi, usePageMeta, type Column } from '@goepay/ui';
import { useState } from 'react';
import { useParams } from 'react-router';
import { Masked, MerchantLink, BalanceBiz } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { Async, Columns, DetailHead } from '../../components/Layout';
import { LedgerLink } from '../ledger/LedgerLink';
import { enumLabel } from '../../lib/options';
import { P } from '../../lib/perms';
import { useDict, useGet, useInvalidate, useSetData } from '../../lib/query';
import type { BalanceRecord, TransferDetail as Detail } from '../../lib/types';

const T = {
  title: '代付详情',
  crumbs: ['转账付款', '代付记录', '代付详情'],
  back: '返回代付记录',
  sub: (payer: string, at: string) => `出资方 ${payer} · 创建于 ${at}`,
  platform: '平台',
  sync: '同步结果',
  syncOk: (s: number) => (s === 0 ? '上游仍在处理中' : s === 1 ? '已同步：代付成功' : '已同步：代付失败，扣款已退回'),
  fail: '人工作废',
  failTitle: '人工作废代付单',
  failWarn: '作废前系统会先向上游查询：已付款或仍在处理中的不能作废。作废后代付单置为失败、商户扣款原路退回；由结算打款产生的，结算单同时退回待结算。',
  failForce: '已核实未出款',
  failForceHint: '仅当上游查不到这笔代付、或无法查询时才需要勾选：请先到上游后台核实确实没有出款。如实际已出款，作废会造成资金损失。',
  failReason: '作废原因',
  failReasonPh: '如：已联系上游确认未出款',
  failOk: '已作废，扣款已退回',
  info: '代付信息',
  bizNo: '代付单号',
  outBizNo: '商户单号',
  merchant: '出资方',
  payType: '代付方式',
  account: '收款账号',
  name: '收款人',
  channel: '代付通道',
  apiNo: '上游单号',
  source: '来源',
  remark: '备注',
  created: '创建时间',
  paid: '完成时间',
  result: '上游结果',
  confirmPackage: '收款确认凭据',
  money: '金额',
  amount: '代付金额',
  fee: '手续费',
  cost: '扣款总额',
  platformPaid: '平台出资，不扣商户余额',
  settleDeducted: '已在结算单中扣除',
  settlement: '关联结算单',
  sId: '结算单号',
  sStatus: '结算状态',
  sReal: '实际到账',
  records: '余额流水',
  rTime: '时间',
  rBiz: '类型',
  rAmount: '变动金额',
  rAfter: '变动后余额',
  rRemark: '备注',
  noRecords: '暂无余额流水',
  pending: '代付处理中，定时任务会自动向上游查询收敛；也可手动同步结果。',
  failed: '代付失败',
};

export default function TransferDetail() {
  const { bizNo = '' } = useParams();
  usePageMeta({ title: `${T.title} …${bizNo.slice(-6)}`, crumbs: T.crumbs });
  const path = `/transfers/${bizNo}`;
  const q = useGet<Detail>(path);
  return <Async query={q}>{(d) => <View d={d} path={path} />}</Async>;
}

/** 两位小数的元字符串相减（避免浮点）。 */
function sub(a: string, b: string): string {
  const cents = (s: string) => {
    const [i, f = ''] = s.replace('-', '').split('.');
    const v = Number(i) * 100 + Number((f + '00').slice(0, 2));
    return s.startsWith('-') ? -v : v;
  };
  const d = cents(a) - cents(b);
  const abs = Math.abs(d);
  return `${d < 0 ? '-' : ''}${Math.floor(abs / 100)}.${String(abs % 100).padStart(2, '0')}`;
}

function View({ d, path }: { d: Detail; path: string }) {
  const api = useApi();
  const dict = useDict();
  const setData = useSetData();
  const invalidate = useInvalidate();
  const [syncing, setSyncing] = useState(false);
  const t = d.transfer;
  const fromSettle = t.source === 3 && !!d.settlement;
  const platform = !t.merchant_id && !fromSettle;
  const payerId = fromSettle ? d.settlement?.merchant_id : t.merchant_id;
  const payerName = fromSettle ? d.settlement?.merchant_name : t.merchant_name;

  const refresh = () => invalidate('/transfers', '/settlements', '/badges', '/dashboard');

  const sync = async () => {
    setSyncing(true);
    try {
      const x = await api.post<Detail>(`${path}/sync`);
      setData(path, x);
      (x.transfer.status === 0 ? toast.info : toast.success)(T.syncOk(x.transfer.status));
      refresh();
    } catch (err) {
      // 上游查询失败时 data 里带当前详情（代付单保持处理中）
      if (err instanceof ApiError && err.data && typeof err.data === 'object' && 'transfer' in err.data) setData(path, err.data as Detail);
      toast.error(errorMessage(err));
    } finally {
      setSyncing(false);
    }
  };

  const fail = async () => {
    const x = await formDialog({
      title: T.failTitle,
      tone: 'danger',
      submitText: T.fail,
      description: <Alert tone="danger">{T.failWarn}</Alert>,
      fields: [{ name: 'reason', label: T.failReason, type: 'textarea', required: true, maxLength: 200, rows: 2, placeholder: T.failReasonPh },
        { name: 'force', label: T.failForce, type: 'checkbox', help: T.failForceHint },
      ],
      onSubmit: (v) => api.post<Detail>(`${path}/fail`, { reason: v.reason, force: !!v.force }),
    });
    if (x) {
      setData(path, x);
      toast.success(T.failOk);
      refresh();
    }
  };

  const recordCols: Column<BalanceRecord>[] = [
    { key: 'created_at', title: T.rTime, render: (r) => formatTime(r.created_at) },
    { key: 'biz', title: T.rBiz, render: (r) => <BalanceBiz type={r.biz_type} direction={r.direction} /> },
    { key: 'amount', title: T.rAmount, align: 'right', render: (r) => <span className={r.direction === 1 ? 'ad-success-text pa-num' : 'ad-danger-text pa-num'}>{formatMoney(r.direction === 1 ? r.amount : `-${r.amount}`, { sign: true })}</span> },
    { key: 'balance_after', title: T.rAfter, align: 'right', render: (r) => <span className="pa-num">{formatMoney(r.balance_after)}</span> },
    { key: 'remark', title: T.rRemark, wrap: true, render: (r) => r.remark || '-' },
  ];

  return (
    <>
      <DetailHead
        back="/transfers"
        backLabel={T.back}
        title={t.biz_no}
        mono
        copyText={t.biz_no}
        tags={
          <>
            <StatusBadge kind="transfer" value={t.status} />
            <StatusBadge kind="transferSource" value={t.source} plain />
          </>
        }
        sub={T.sub(platform ? T.platform : `商户 ${payerId} ${payerName ?? ''}`.trim(), formatTime(t.created_at))}
        actions={
          <>
            <LedgerLink bizNo={t.biz_no} />
            {(d.actions.sync || d.actions.fail) && (
              <Can perm={P.transferOperate}>
                {d.actions.sync && (
                  <Button icon="refresh" loading={syncing} onClick={() => void sync()}>
                    {T.sync}
                  </Button>
                )}
                {d.actions.fail && (
                  <Button variant="danger" icon="x-circle" onClick={() => void fail()}>
                    {T.fail}
                  </Button>
                )}
              </Can>
            )}
          </>
        }
      />
      {t.status === 0 && <Alert tone="info">{T.pending}</Alert>}
      {t.status === 2 && t.result && <Alert tone="danger" title={T.failed}>{t.result}</Alert>}
      <Columns
        main={
          <>
            <Card title={T.info}>
              <Descriptions
                columns={2}
                items={[
                  { label: T.bizNo, value: t.biz_no, mono: true },
                  { label: T.outBizNo, value: t.out_biz_no || '-', mono: true },
                  { label: T.merchant, value: <MerchantLink id={payerId} name={payerName} /> },
                  { label: T.payType, value: enumLabel(dict, 'transfer_type', t.pay_type) },
                  { label: T.account, value: <Masked value={t.account} mask={maskAccount} mono /> },
                  { label: T.name, value: <Masked value={t.name} mask={maskName} /> },
                  { label: T.channel, value: t.channel_id ? `#${t.channel_id} ${t.channel_name ?? ''}` : '-' },
                  { label: T.apiNo, value: t.api_order_no || '-', mono: true },
                  { label: T.source, value: <StatusBadge kind="transferSource" value={t.source} plain /> },
                  { label: T.remark, value: t.remark || '-' },
                  { label: T.created, value: formatTime(t.created_at) },
                  { label: T.paid, value: formatTime(t.paid_at) },
                  { label: T.result, value: t.result || '-', wide: true },
                  ...(t.confirm_package ? [{ label: T.confirmPackage, value: t.confirm_package, mono: true, wide: true }] : []),
                ]}
              />
            </Card>
            {!platform && !fromSettle && (
              <Card title={T.records}>
                <Table columns={recordCols} rows={d.balance_records} rowKey="id" empty={T.noRecords} caption={T.records} />
              </Card>
            )}
          </>
        }
        side={
          <>
            <Card title={T.money}>
              <Descriptions
                alignRight
                items={[
                  { label: T.amount, value: <Money value={t.amount} /> },
                  { label: T.fee, value: platform || fromSettle ? '-' : formatMoney(sub(t.cost_amount, t.amount)) },
                  { label: T.cost, value: platform ? T.platformPaid : fromSettle ? T.settleDeducted : formatMoney(t.cost_amount) },
                ]}
              />
            </Card>
            {d.settlement && (
              <Card title={T.settlement}>
                <Descriptions
                  items={[
                    { label: T.sId, value: <TextLink to={`/settlements/${d.settlement.id}`} mono>{`#${d.settlement.id}`}</TextLink> },
                    { label: T.sStatus, value: <StatusBadge kind="settlement" value={d.settlement.status} /> },
                    { label: T.sReal, value: formatMoney(d.settlement.real_amount) },
                  ]}
                />
              </Card>
            )}
          </>
        }
      />
    </>
  );
}
