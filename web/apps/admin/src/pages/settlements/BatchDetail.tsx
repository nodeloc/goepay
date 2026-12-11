import { Button, Can, Card, Money, StatusBadge, Table, TextLink, TwoLine, confirm, errorMessage, formatCount, formatMoney, formatTime, maskAccount, maskName, toast, useApi, usePageMeta, type Column } from '@goepay/ui';
import { useState } from 'react';
import { useParams } from 'react-router';
import { ExportButton, MerchantLink } from '../../components/Bits';
import { Async, DetailHead } from '../../components/Layout';
import { P } from '../../lib/perms';
import { useGet, useInvalidate } from '../../lib/query';
import type { Settlement, SettleBatch } from '../../lib/types';

const T = {
  title: '结算批次',
  crumbs: ['结算管理', '结算记录', '结算批次'],
  back: '返回结算批次',
  sub: (b: SettleBatch) => `${formatCount(b.count)} 笔 · 合计 ${formatMoney(b.total_amount)} · 生成于 ${formatTime(b.created_at)}`,
  export: '导出明细',
  doneAll: '全部标记完成',
  doneTitle: (no: string) => `把批次 ${no} 内仍待结算的结算单全部标记为已完成？`,
  doneContent: '表示该批次已在线下统一打款完成，操作不可撤销；不会经代付通道打款。',
  doneOk: (n: number) => `已完成 ${n} 张结算单`,
  items: '批次明细',
  colNo: '结算单号',
  colMerchant: '商户',
  colAccount: '收款账户',
  colAmount: '结算金额',
  colFee: '手续费',
  colReal: '实际到账',
  colStatus: '状态',
  colTime: '完成时间',
  empty: '批次内没有结算单',
};

interface Detail {
  batch: SettleBatch;
  items: Settlement[];
}

export default function BatchDetail() {
  const { batchNo = '' } = useParams();
  usePageMeta({ title: `${T.title} ${batchNo}`, crumbs: T.crumbs });
  const path = `/settle-batches/${batchNo}`;
  const q = useGet<Detail>(path);
  return <Async query={q}>{(d) => <View d={d} />}</Async>;
}

function View({ d }: { d: Detail }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const [busy, setBusy] = useState(false);
  const b = d.batch;
  const pending = d.items.filter((s) => s.status === 0).length;

  const doneAll = async () => {
    if (!(await confirm({ title: T.doneTitle(b.batch_no), content: T.doneContent, confirmText: T.doneAll }))) return;
    setBusy(true);
    try {
      const r = await api.post<{ completed: number }>(`/settle-batches/${b.batch_no}/complete`);
      toast.success(T.doneOk(r.completed));
      invalidate('/settle-batches', '/settlements', '/badges', '/dashboard');
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const columns: Column<Settlement>[] = [
    { key: 'id', title: T.colNo, render: (r) => <TextLink to={`/settlements/${r.id}`} mono>{`#${r.id}`}</TextLink> },
    { key: 'merchant', title: T.colMerchant, render: (r) => <MerchantLink id={r.merchant_id} name={r.merchant_name} /> },
    { key: 'account', title: T.colAccount, render: (r) => <TwoLine top={`${r.settle_type_text ?? ''} ${maskAccount(r.account)}`} bottom={maskName(r.name)} /> },
    { key: 'amount', title: T.colAmount, align: 'right', render: (r) => <span className="pa-num">{formatMoney(r.amount)}</span> },
    { key: 'fee', title: T.colFee, align: 'right', render: (r) => <span className="pa-num">{formatMoney(r.fee)}</span> },
    { key: 'real', title: T.colReal, align: 'right', render: (r) => <Money value={r.real_amount} /> },
    { key: 'status', title: T.colStatus, render: (r) => <StatusBadge kind="settlement" value={r.status} /> },
    { key: 'finished_at', title: T.colTime, render: (r) => formatTime(r.finished_at) },
  ];

  return (
    <>
      <DetailHead
        back="/settlements?view=batches"
        backLabel={T.back}
        title={b.batch_no}
        mono
        copyText={b.batch_no}
        tags={<StatusBadge kind="settleBatch" value={b.status} />}
        sub={T.sub(b)}
        actions={
          <>
            <ExportButton path={`/settle-batches/${b.batch_no}/export`} label={T.export} size="md" />
            {b.status === 0 && pending > 0 && (
              <Can perm={P.settleOperate}>
                <Button variant="primary" icon="check" loading={busy} onClick={() => void doneAll()}>
                  {T.doneAll}
                </Button>
              </Can>
            )}
          </>
        }
      />
      <Card title={T.items}>
        <Table columns={columns} rows={d.items} rowKey="id" empty={T.empty} caption={T.items} />
      </Card>
    </>
  );
}
