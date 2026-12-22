import { useQuery } from '@tanstack/react-query';
import { useState, type ReactNode } from 'react';
import { ApiError, errorMessage } from '../api/client';
import { useApi } from '../api/query';
import { Alert, ErrorState, Loading } from '../components/Display';
import { FormField } from '../components/Field';
import { confirm } from '../components/Modal';
import { toast } from '../components/Toast';
import { RadioGroup } from '../components/Toggles';
import { formatMoney } from '../format/money';
import { ApplyForm } from './ApplyForm';
import type { ApplyAuthorize, ApplyFormData, ApplyInfo } from './types';

export interface ApplyEditorProps {
  /** 进件渠道 ID */
  channelId: number;
  /** 编辑已有申请（草稿 / 被驳回）时传申请 ID */
  applymentId?: number;
  /** 后台代商户填写时传商户 ID（新建与上传都需要） */
  merchantId?: number;
  /** 初始主体类型；不传时取接口返回的（第一个） */
  mchType?: string;
  /** 允许切换主体类型，默认 true */
  allowMchTypeChange?: boolean;
  /**
   * 保存成功：`submitted` 为真表示已提交审核。
   * 保存草稿后表单保持在当前页（新建的草稿之后会走 PUT 更新）。
   */
  onSaved: (id: number, submitted: boolean) => void;
  /** 提交按钮文案，默认「提交审核」 */
  submitText?: string;
  /** 底栏左侧的附加按钮（如「取消」） */
  extraActions?: ReactNode;
  /** 提交审核时收集登录密码（商户中心）；保存草稿不需要 */
  authorize?: ApplyAuthorize;
}

function pickId(r: unknown): number | undefined {
  if (!r || typeof r !== 'object') return undefined;
  const o = r as { id?: unknown; applyment?: { id?: unknown } };
  const id = typeof o.id === 'number' ? o.id : typeof o.applyment?.id === 'number' ? o.applyment.id : undefined;
  return id && id > 0 ? id : undefined;
}

/**
 * 进件表单编辑器：取表单（`GET /applyments/form`）→ 选主体类型 → 动态表单 → 新建（POST）或修改（PUT）。
 * 管理后台（代商户填写）与商户中心共用。
 */
export function ApplyEditor({ channelId, applymentId, merchantId, mchType: initialType, allowMchTypeChange = true, onSaved, submitText, extraActions, authorize }: ApplyEditorProps) {
  const api = useApi();
  const [mchType, setMchType] = useState(initialType ?? '');
  const [savedId, setSavedId] = useState<number | undefined>(applymentId);
  const [dirty, setDirty] = useState(false);
  const path = '/applyments/form';
  const params = { apply_channel_id: channelId, mch_type: mchType, id: applymentId, merchant_id: merchantId };
  const q = useQuery({
    queryKey: [api.base, path, params],
    queryFn: ({ signal }) => api.get<ApplyFormData>(path, params, { signal }),
    staleTime: Infinity,
    gcTime: 0,
  });

  if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  if (!q.data) return <Loading />;
  const d = q.data;
  const types = d.mch_types ?? [];
  const current = d.mch_type || mchType;

  const switchType = async (v: string) => {
    if (v === current) return;
    if (dirty && !(await confirm({ title: '切换主体类型？', content: '不同主体类型的表单不同，切换后当前已填写但未保存的内容会丢失。', confirmText: '切换', tone: 'danger' }))) return;
    setDirty(false);
    setMchType(v);
  };

  const save = async (info: ApplyInfo, submit: boolean) => {
    try {
      let id = savedId;
      const send = async (extra: Record<string, unknown>) => {
        if (id) {
          await api.put(`/applyments/${id}`, { ...extra, mch_type: current, info, submit });
        } else {
          const r = await api.post('/applyments', { ...extra, apply_channel_id: channelId, mch_type: current, info, submit, ...(merchantId ? { merchant_id: merchantId } : {}) });
          id = pickId(r);
          if (id) setSavedId(id);
        }
      };
      if (submit && authorize) {
        const done = await authorize({ title: '提交审核？', content: '提交后在审核结果出来前不能修改。', confirmText: '提交' }, send);
        if (!done) return;
      } else {
        await send({});
      }
      setDirty(false);
      toast.success(submit ? '已提交，等待上游审核' : '草稿已保存');
      if (id) onSaved(id, submit);
    } catch (err) {
      // 新建并提交时：草稿可能已保存、只是提交失败（如余额不足），后端在错误里带回申请 ID，之后改走 PUT
      const id = err instanceof ApiError ? pickId(err.data) : undefined;
      if (id && !savedId) setSavedId(id);
      toast.error(errorMessage(err), 6000);
      throw err;
    }
  };

  const header = (
    <>
      {Number(d.price) > 0 && !d.paid && (
        <Alert tone="warning">
          进件费 {formatMoney(d.price)}：首次提交审核时从账户余额扣除，余额不足时无法提交；被驳回后修改重新提交不再收费。
        </Alert>
      )}
      {d.apply_channel.description && <Alert tone="info">{d.apply_channel.description}</Alert>}
      {types.length > 0 && (
        <FormField label="主体类型" required help={savedId && allowMchTypeChange ? '修改主体类型后需要重新填写对应的资料' : undefined}>
          <RadioGroup aria-label="主体类型" value={current} options={types} disabled={!allowMchTypeChange} onChange={(v) => void switchType(v)} />
        </FormField>
      )}
    </>
  );

  return <ApplyForm key={current} schema={d.form} initial={d.info} channelId={channelId} merchantId={merchantId} onSave={save} onEdit={() => !dirty && setDirty(true)} header={header} submitText={submitText} extraActions={extraActions} />;
}
