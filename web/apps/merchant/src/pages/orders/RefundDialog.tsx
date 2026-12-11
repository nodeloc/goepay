import { Alert, Button, Descriptions, FormField, Input, Textarea, formatMoney, toast, useApi, useSession } from '@goepay/ui';
import { useState } from 'react';
import { SensitiveDialog } from '../../components/SensitiveDialog';
import { cleanAmount, compareAmount, isAmount, newBizNo } from '../../lib/format';
import { useInvalidate } from '../../lib/query';
import type { OrderDetail, Refund } from '../../types';

const T = {
  title: '发起退款',
  order: '订单号',
  paid: '买家实付',
  refundable: '可退金额',
  amount: '退款金额',
  all: '全部',
  amountRequired: '请输入退款金额',
  amountInvalid: '金额格式不正确，最多两位小数',
  amountOver: (v: string) => `不能超过可退金额 ${v}`,
  reason: '退款原因',
  reasonPlaceholder: '选填，最多 200 个字',
  note: '退款金额将原路退回买家，并从商户余额中扣除相应款项。提交后无法撤销。',
  confirm: '确认退款',
  done: '退款成功',
  pending: '退款已提交，上游处理中，请稍后查看结果',
};

export interface RefundDialogProps {
  open: boolean;
  onClose: () => void;
  detail: OrderDetail;
}

/** 订单退款弹窗：`POST /orders/{trade_no}/refund`，需要二次验证登录密码。 */
export function RefundDialog({ open, onClose, detail }: RefundDialogProps) {
  return open ? <Body onClose={onClose} detail={detail} /> : null;
}

function Body({ onClose, detail }: Omit<RefundDialogProps, 'open'>) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { refresh } = useSession();
  const { order, refundable } = detail;
  const [amount, setAmount] = useState(refundable);
  const [reason, setReason] = useState('');
  const [amountError, setAmountError] = useState<string | null>(null);
  // 幂等键：弹窗打开时生成，网络超时后重试复用同一个值，不会重复退款
  const [outRefundNo] = useState(() => newBizNo('RF'));

  const validate = () => {
    let err: string | null = null;
    if (!amount) err = T.amountRequired;
    else if (!isAmount(amount)) err = T.amountInvalid;
    else if (compareAmount(amount, refundable) > 0) err = T.amountOver(formatMoney(refundable));
    setAmountError(err);
    return err === null;
  };

  const submit = async (password: string) => {
    const refund = await api.post<Refund>(`/orders/${order.trade_no}/refund`, { amount, reason: reason.trim() || undefined, out_refund_no: outRefundNo, password });
    if (refund.status === 1) toast.success(T.done);
    else toast.info(T.pending);
    invalidate('/orders', '/refunds', '/balance-records', '/overview');
    void refresh();
    onClose();
  };

  return (
    <SensitiveDialog open onClose={onClose} title={T.title} confirmText={T.confirm} tone="danger" validate={validate} onSubmit={submit}>
      <Descriptions
        items={[
          { label: T.order, value: order.trade_no, mono: true },
          { label: T.paid, value: formatMoney(order.pay_amount) },
          { label: T.refundable, value: formatMoney(refundable) },
        ]}
      />
      <FormField label={T.amount} required error={amountError}>
        <Input
          name="amount"
          inputMode="decimal"
          autoComplete="off"
          prefix="¥"
          value={amount}
          onValueChange={(v) => setAmount(cleanAmount(v))}
          data-autofocus
          suffix={
            <Button size="sm" variant="text" onClick={() => setAmount(refundable)}>
              {T.all}
            </Button>
          }
        />
      </FormField>
      <FormField label={T.reason}>
        <Textarea name="reason" rows={2} maxLength={200} placeholder={T.reasonPlaceholder} value={reason} onValueChange={setReason} />
      </FormField>
      <Alert tone="warning">{T.note}</Alert>
    </SensitiveDialog>
  );
}
