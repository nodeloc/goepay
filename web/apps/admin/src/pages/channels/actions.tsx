import { Alert, Button, ButtonAnchor, ButtonLink, Descriptions, Modal, Money, confirm, errorMessage, toast, type ApiClient } from '@goepay/ui';
import { useState } from 'react';
import { formDialog } from '../../components/FormDialog';
import type { ChannelDetail } from '../../lib/types';

/** 通道操作（列表与编辑页共用）的文案。 */
export const CT = {
  enableTitle: (name: string) => `开启通道「${name}」？`,
  enableBody: '开启后新订单会按商户组规则路由到这个通道，请确认参数已正确配置并测试通过。',
  disableTitle: (name: string) => `关闭通道「${name}」？`,
  disableBody: '关闭后新订单不再路由到这个通道；已创建的订单不受影响。',
  enabled: '通道已开启',
  disabled: '通道已关闭',
  copyTitle: (name: string) => `复制通道「${name}」？`,
  copyBody: '将复制通道及其参数（含密钥），副本名称加「（副本）」且默认关闭。',
  copied: '已复制通道',
  deleteTitle: (name: string) => `删除通道「${name}」？`,
  deleteBody: '删除后不可恢复。已有订单 / 代付记录、被商户组规则指定或在轮询组中的通道不能删除，可改为关闭。',
  deleted: '通道已删除',
  testTitle: (name: string) => `测试通道「${name}」`,
  testDesc: '创建一笔业务类型为「测试支付」的订单，打开支付页完成支付即可验证通道。支付成功的测试订单会像普通订单一样给收款商户入账。',
  amount: '测试金额',
  merchant: '收款商户号',
  merchantHelp: '留空使用系统设置里的「测试支付收款商户」。已配置时只能记到它名下；未配置时仅超级管理员可以指定商户',
  device: '模拟设备',
  devices: [
    { value: 'pc', label: '电脑' },
    { value: 'mobile', label: '手机浏览器' },
    { value: 'wechat', label: '微信内' },
    { value: 'alipay', label: '支付宝内' },
    { value: 'qq', label: 'QQ 内' },
  ],
  testSubmit: '创建测试订单',
  testDone: '测试订单已创建',
  testDoneDesc: '在新窗口打开支付页完成支付；支付结果可在订单详情查看。',
  tradeNo: '订单号',
  payAmount: '支付金额',
  openPay: '打开支付页',
  viewOrder: '查看订单',
  close: '关闭',
  balance: (v: string) => `上游账户余额：${v}`,
  amountMax: '测试金额不能超过 1000 元',
};

export interface TestResult {
  trade_no: string;
  amount: string;
  pay_amount: string;
  pay_url: string;
}

export async function toggleChannel(api: ApiClient, id: number, name: string, on: boolean): Promise<boolean> {
  const ok = await confirm({ title: on ? CT.enableTitle(name) : CT.disableTitle(name), content: on ? CT.enableBody : CT.disableBody, tone: on ? 'primary' : 'danger', confirmText: on ? '开启' : '关闭' });
  if (!ok) return false;
  try {
    await api.post(`/channels/${id}/status`, { status: on ? 1 : 0 });
    toast.success(on ? CT.enabled : CT.disabled);
    return true;
  } catch (err) {
    toast.error(errorMessage(err));
    return false;
  }
}

export async function copyChannel(api: ApiClient, id: number, name: string): Promise<ChannelDetail | undefined> {
  if (!(await confirm({ title: CT.copyTitle(name), content: CT.copyBody, confirmText: '复制' }))) return undefined;
  try {
    const d = await api.post<ChannelDetail>(`/channels/${id}/copy`);
    toast.success(CT.copied);
    return d;
  } catch (err) {
    toast.error(errorMessage(err));
    return undefined;
  }
}

export async function deleteChannel(api: ApiClient, id: number, name: string): Promise<boolean> {
  if (!(await confirm({ title: CT.deleteTitle(name), content: CT.deleteBody, tone: 'danger', confirmText: '删除' }))) return false;
  try {
    await api.delete(`/channels/${id}`);
    toast.success(CT.deleted);
    return true;
  } catch (err) {
    toast.error(errorMessage(err));
    return false;
  }
}

export async function channelBalance(api: ApiClient, id: number): Promise<void> {
  try {
    const r = await api.get<{ balance: string }>(`/channels/${id}/balance`);
    toast.success(CT.balance(r.balance), 8000);
  } catch (err) {
    toast.error(errorMessage(err));
  }
}

/** 弹出测试支付表单；成功返回测试订单。 */
export function testChannel(api: ApiClient, id: number, name: string): Promise<TestResult | undefined> {
  return formDialog<TestResult>({
    title: CT.testTitle(name),
    description: CT.testDesc,
    submitText: CT.testSubmit,
    fields: [
      { name: 'amount', label: CT.amount, type: 'money', value: '0.01', required: true, validate: (v) => (Number(v) > 1000 ? CT.amountMax : Number(v) <= 0 ? '金额必须大于 0' : undefined) },
      { name: 'merchant_id', label: CT.merchant, type: 'number', help: CT.merchantHelp },
      { name: 'device', label: CT.device, type: 'select', value: 'pc', options: CT.devices },
    ],
    onSubmit: (v) =>
      api.post<TestResult>(`/channels/${id}/test`, {
        amount: v.amount,
        device: v.device || 'pc',
        ...(v.merchant_id ? { merchant_id: Number(v.merchant_id) } : {}),
      }),
  });
}

/** 测试订单创建成功后的结果弹窗。 */
export function TestResultModal({ result, onClose }: { result: TestResult | null; onClose: () => void }) {
  return (
    <Modal
      open={result !== null}
      onClose={onClose}
      title={CT.testDone}
      width={520}
      footer={
        result && (
          <>
            <Button onClick={onClose}>{CT.close}</Button>
            <ButtonLink to={`/orders/${result.trade_no}`} onClick={onClose}>
              {CT.viewOrder}
            </ButtonLink>
            <ButtonAnchor variant="primary" icon="external" href={result.pay_url} target="_blank" rel="noopener noreferrer" data-autofocus>
              {CT.openPay}
            </ButtonAnchor>
          </>
        )
      }
    >
      {result && (
        <div className="ad-form">
          <Alert tone="success">{CT.testDoneDesc}</Alert>
          <Descriptions
            items={[
              { label: CT.tradeNo, value: result.trade_no, mono: true },
              { label: CT.payAmount, value: <Money value={result.pay_amount} /> },
            ]}
          />
        </div>
      )}
    </Modal>
  );
}

/** 页面里持有测试结果弹窗状态的小 hook。 */
export function useTestChannel(api: ApiClient) {
  const [result, setResult] = useState<TestResult | null>(null);
  const run = async (id: number, name: string) => {
    const r = await testChannel(api, id, name);
    if (r) setResult(r);
  };
  return { run, modal: <TestResultModal result={result} onClose={() => setResult(null)} /> };
}

