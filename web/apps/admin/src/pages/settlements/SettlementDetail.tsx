import { Alert, Button, Can, Card, Descriptions, Money, StatusBadge, Table, Tag, TextLink, formatMoney, formatTime, maskAccount, maskName, toast, useApi, usePageMeta, type Column } from '@goepay/ui';
import { useParams } from 'react-router';
import { Masked, MerchantLink, BalanceBiz } from '../../components/Bits';
import { Async, Columns, DetailHead } from '../../components/Layout';
import { LedgerLink } from '../ledger/LedgerLink';
import { P } from '../../lib/perms';
import { useGet, useInvalidate, useSetData } from '../../lib/query';
import type { BalanceRecord, SettlementDetail as Detail } from '../../lib/types';
import { ST, completeDialog, payDialog, rejectDialog, useTransferChannels } from './shared';

const T = {
  title: '结算详情',
  crumbs: ['结算管理', '结算记录', '结算详情'],
  back: '返回结算记录',
  heading: (id: number) => `结算单 #${id}`,
  sub: (merchant: string, at: string) => `商户 ${merchant} · 生成于 ${at}`,
  auto: '自动结算',
  manual: '手动生成',
  info: '结算信息',
  id: '结算单号',
  merchant: '商户',
  source: '生成方式',
  batch: '批次号',
  settleType: '收款方式',
  account: '收款账号',
  name: '收款人',
  created: '生成时间',
  finished: '完成时间',
  result: '处理结果',
  transferNo: '代付单号',
  money: '金额明细',
  amount: '结算金额（从余额扣除）',
  fee: '结算手续费',
  real: '实际到账',
  transfer: '关联代付单',
  bizNo: '代付单号',
  tStatus: '代付状态',
  channel: '代付通道',
  apiNo: '上游单号',
  tResult: '上游结果',
  records: '余额流水',
  rTime: '时间',
  rBiz: '类型',
  rAmount: '变动金额',
  rAfter: '变动后余额',
  rRemark: '备注',
  noRecords: '暂无余额流水',
  failed: '上次打款失败',
};

export default function SettlementDetail() {
  const { id = '' } = useParams();
  usePageMeta({ title: `${T.title} #${id}`, crumbs: T.crumbs });
  const path = `/settlements/${id}`;
  const q = useGet<Detail>(path);
  return <Async query={q}>{(d) => <View d={d} path={path} />}</Async>;
}

function View({ d, path }: { d: Detail; path: string }) {
  const api = useApi();
  const setData = useSetData();
  const invalidate = useInvalidate();
  const s = d.settlement;
  const anyAction = d.actions.pay || d.actions.complete || d.actions.reject;
  const channels = useTransferChannels(anyAction);
  const done = (msg: string | ((x: Detail) => string)) => (x: Detail | undefined) => {
    if (!x) return;
    setData(path, x);
    toast.success(typeof msg === 'string' ? msg : msg(x));
    invalidate('/settlements', '/settle-batches', '/badges', '/dashboard', '/transfers');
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
        back="/settlements"
        backLabel={T.back}
        title={T.heading(s.id)}
        tags={
          <>
            <StatusBadge kind="settlement" value={s.status} />
            <Tag tone="info" plain>
              {s.auto ? T.auto : T.manual}
            </Tag>
          </>
        }
        sub={T.sub(`${s.merchant_id} ${s.merchant_name ?? ''}`.trim(), formatTime(s.created_at))}
        actions={
          <>
            <LedgerLink bizNo={s.id} />
            {anyAction && (
              <Can perm={P.settleOperate}>
                {d.actions.complete && (
                  <Button icon="check" onClick={() => void completeDialog(api, s).then(done(ST.completeOk))}>
                    {ST.complete}
                  </Button>
                )}
                {d.actions.reject && (
                  <Button variant="danger" icon="undo" onClick={() => void rejectDialog(api, s).then(done(ST.rejectOk))}>
                    {ST.reject}
                  </Button>
                )}
                {d.actions.pay && (
                  <Button variant="primary" icon="send" onClick={() => void payDialog(api, s, channels).then(done(ST.payOk))}>
                    {s.result ? '重新打款' : ST.pay}
                  </Button>
                )}
              </Can>
            )}
          </>
        }
      />
      {s.status === 0 && s.result && <Alert tone="warning" title={T.failed}>{s.result}</Alert>}
      <Columns
        main={
          <>
            <Card title={T.info}>
              <Descriptions
                columns={2}
                items={[
                  { label: T.id, value: `#${s.id}`, mono: true },
                  { label: T.merchant, value: <MerchantLink id={s.merchant_id} name={s.merchant_name} /> },
                  { label: T.source, value: s.auto ? T.auto : T.manual },
                  { label: T.batch, value: s.batch_no ? <TextLink to={`/settle-batches/${s.batch_no}`} mono>{s.batch_no}</TextLink> : '-' },
                  { label: T.settleType, value: s.settle_type_text ?? '-' },
                  { label: T.account, value: <Masked value={s.account} mask={maskAccount} mono /> },
                  { label: T.name, value: <Masked value={s.name} mask={maskName} /> },
                  { label: T.created, value: formatTime(s.created_at) },
                  { label: T.finished, value: formatTime(s.finished_at) },
                  { label: T.transferNo, value: s.transfer_no ? <TextLink to={`/transfers/${s.transfer_no}`} mono>{s.transfer_no}</TextLink> : '-' },
                  { label: T.result, value: s.result || '-', wide: true },
                ]}
              />
            </Card>
            {d.transfer && (
              <Card title={T.transfer}>
                <Descriptions
                  columns={2}
                  items={[
                    { label: T.bizNo, value: <TextLink to={`/transfers/${d.transfer.biz_no}`} mono>{d.transfer.biz_no}</TextLink> },
                    { label: T.tStatus, value: <StatusBadge kind="transfer" value={d.transfer.status} /> },
                    { label: T.channel, value: d.transfer.channel_name ? `#${d.transfer.channel_id} ${d.transfer.channel_name}` : `#${d.transfer.channel_id}` },
                    { label: T.apiNo, value: d.transfer.api_order_no || '-', mono: true },
                    { label: T.tResult, value: d.transfer.result || '-', wide: true },
                  ]}
                />
              </Card>
            )}
            <Card title={T.records}>
              <Table columns={recordCols} rows={d.balance_records} rowKey="id" empty={T.noRecords} caption={T.records} />
            </Card>
          </>
        }
        side={
          <Card title={T.money}>
            <Descriptions
              alignRight
              items={[
                { label: T.amount, value: formatMoney(s.amount) },
                { label: T.fee, value: <span className="ad-danger-text">{formatMoney(`-${s.fee}`)}</span> },
                { label: T.real, value: <Money value={s.real_amount} /> },
              ]}
            />
          </Card>
        }
      />
    </>
  );
}
