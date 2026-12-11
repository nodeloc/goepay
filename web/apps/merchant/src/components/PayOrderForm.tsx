import { Alert, Button, ButtonAnchor, Card, Copyable, Descriptions, FormField, Input, PayMethod, TextLink, errorMessage, formatMoney, useApi, useSession } from '@goepay/ui';
import { useId, useState, type FormEvent, type ReactNode } from 'react';
import { cleanAmount, compareAmount, isAmount, isZeroAmount } from '../lib/format';
import { useInvalidate } from '../lib/query';
import type { PayOrderResult } from '../types';

const T = {
  amount: '金额',
  amountRequired: '请输入金额',
  amountInvalid: '金额格式不正确，最多两位小数',
  amountMin: (v: string) => `不能低于 ${v}`,
  amountMax: (v: string) => `不能超过 ${v}`,
  payType: '支付方式',
  cashier: '收银台选择',
  cashierHint: '不指定支付方式时，付款人在收银台页面自行选择',
  noPayType: '当前没有可用的支付方式，暂时无法下单。',
  created: '订单已创建',
  createdSub: '请在新打开的页面完成支付。如果浏览器拦截了新窗口，点击下方按钮前往。',
  tradeNo: '订单号',
  payUrl: '支付链接',
  goPay: '前往支付',
  viewOrder: '查看订单',
  again: '再下一单',
  refresh: '我已完成支付',
};

export interface PayOrderFormProps {
  /** 下单接口：`/tools/test-pay` 或 `/tools/recharge` */
  endpoint: string;
  title: string;
  sub?: ReactNode;
  submitText: string;
  /** 金额下限 / 上限（元字符串；上限 "0.00" 表示不限） */
  min?: string;
  max?: string;
  /** 快捷金额 */
  presets: string[];
  payTypes: { name: string; show_name: string }[];
  /** 不可用时的原因（功能未开放、账号状态异常）；提供后表单禁用 */
  disabledReason?: string | null;
  /** 订单是否记在当前商户名下（测试支付可能记在平台指定的测试商户名下，此时不给「查看订单」链接） */
  ownOrder?: boolean;
}

/** 测试支付 / 余额充值共用的下单表单：选金额与支付方式 → 下单 → 新窗口打开收银台。 */
export function PayOrderForm({ endpoint, title, sub, submitText, min, max, presets, payTypes, disabledReason, ownOrder = true }: PayOrderFormProps) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { refresh } = useSession();
  const groupName = useId();
  const [amount, setAmount] = useState(presets[0] ?? '');
  const [payType, setPayType] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [formError, setFormError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<PayOrderResult | null>(null);
  const disabled = Boolean(disabledReason) || payTypes.length === 0;

  const validate = (): boolean => {
    let err: string | null = null;
    if (!amount) err = T.amountRequired;
    else if (!isAmount(amount)) err = T.amountInvalid;
    else if (min && compareAmount(amount, min) < 0) err = T.amountMin(formatMoney(min));
    else if (max && !isZeroAmount(max) && compareAmount(amount, max) > 0) err = T.amountMax(formatMoney(max));
    setError(err);
    return err === null;
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy || disabled) return;
    setFormError(null);
    if (!validate()) return;
    // 先在用户手势内同步打开空白窗口，拿到支付链接后再跳转，避免被浏览器当作弹窗拦截
    const win = window.open('', '_blank');
    setBusy(true);
    try {
      const res = await api.post<PayOrderResult>(endpoint, payType ? { amount, pay_type: payType } : { amount });
      setResult(res);
      if (win) {
        win.opener = null;
        win.location.replace(res.pay_url);
      }
      invalidate('/orders', '/overview');
    } catch (err) {
      win?.close();
      setFormError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  if (result) {
    return (
      <Card title={T.created} sub={T.createdSub}>
        <Descriptions
          items={[
            { label: T.tradeNo, value: <Copyable text={result.trade_no} mono /> },
            { label: T.amount, value: formatMoney(result.amount) },
            { label: T.payUrl, value: <Copyable text={result.pay_url} mono /> },
          ]}
        />
        <div className="mc-form-actions">
          <ButtonAnchor variant="primary" icon="external" href={result.pay_url} target="_blank" rel="noopener noreferrer">
            {T.goPay}
          </ButtonAnchor>
          <Button
            icon="refresh"
            onClick={() => {
              invalidate('/orders', '/overview', '/account', '/tools', '/balance-records');
              void refresh();
            }}
          >
            {T.refresh}
          </Button>
          <Button variant="text" onClick={() => setResult(null)}>
            {T.again}
          </Button>
          {ownOrder && <TextLink to={`/orders/${result.trade_no}`}>{T.viewOrder}</TextLink>}
        </div>
      </Card>
    );
  }

  return (
    <Card title={title} sub={sub}>
      {disabledReason ? <Alert tone="info">{disabledReason}</Alert> : payTypes.length === 0 ? <Alert tone="warning">{T.noPayType}</Alert> : null}
      <form className="mc-form mc-form--narrow" onSubmit={submit} noValidate>
        <FormField label={T.amount} required error={error}>
          <Input
            name="amount"
            inputMode="decimal"
            autoComplete="off"
            prefix="¥"
            disabled={disabled}
            value={amount}
            onValueChange={(v) => {
              setAmount(cleanAmount(v));
              setError(null);
            }}
          />
        </FormField>
        <div className="mc-form-actions" role="group" aria-label={T.amount}>
          {presets.map((p) => (
            <Button key={p} size="sm" variant={amount === p ? 'soft' : 'default'} aria-pressed={amount === p} disabled={disabled} onClick={() => setAmount(p)}>
              {formatMoney(p)}
            </Button>
          ))}
        </div>
        <fieldset className="mc-fieldset" disabled={disabled}>
          <legend className="pa-label">{T.payType}</legend>
          <div className="mc-choice">
            <label>
              <input type="radio" name={groupName} checked={payType === ''} onChange={() => setPayType('')} />
              {T.cashier}
            </label>
            {payTypes.map((p) => (
              <label key={p.name}>
                <input type="radio" name={groupName} checked={payType === p.name} onChange={() => setPayType(p.name)} />
                <PayMethod name={p.name} showName={p.show_name} />
              </label>
            ))}
          </div>
          <p className="mc-hint">{T.cashierHint}</p>
        </fieldset>
        {formError && <Alert tone="danger">{formError}</Alert>}
        <div className="mc-form-actions">
          <Button type="submit" variant="primary" loading={busy} disabled={disabled}>
            {submitText}
          </Button>
        </div>
      </form>
    </Card>
  );
}
