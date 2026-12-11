import { Alert, ApplyEditor, ApplyExtView, ButtonLink, Card, FormField, Input, Select, Tag, errorMessage, maskEmail, usePageMeta, type ApplymentDetail } from '@goepay/ui';
import { useState } from 'react';
import { useNavigate, useParams } from 'react-router';
import { Async, DetailHead } from '../../components/Layout';
import { digits } from '../../lib/ext';
import { useGet, useInvalidate } from '../../lib/query';
import type { ApplyChannel } from './types';

const T = {
  newTitle: '代商户填写',
  editTitle: '修改进件资料',
  crumbs: ['进件管理', '进件商户'],
  back: '返回进件列表',
  backDetail: '返回进件详情',
  target: '选择商户与渠道',
  targetSub: '以商户的名义填写并提交进件申请；进件费从该商户余额扣除',
  merchant: '商户号',
  merchantPh: '输入商户号',
  channel: '进件渠道',
  channelPh: '请选择进件渠道',
  noChannel: '没有启用的进件渠道，请先在「进件渠道」里添加并启用',
  form: '进件资料',
  formHint: '请先填写商户号并选择进件渠道',
  cancel: '取消',
  lookupFail: (m: string) => `无法确认商户：${m}`,
  merchantOk: (s: string) => `商户：${s}`,
  editSub: (no: string, m: number) => `${no} · 商户 ${m}`,
  notEditable: '只有草稿或已驳回、且不在确认中的申请可以修改资料。',
};

interface MerchantBrief {
  merchant: { id: number; email: string | null; phone: string | null; site_url?: string | null; status: number };
}

/** 代商户填写（/applyments/new）与修改资料（/applyments/:id/edit）。 */
export default function ApplymentEdit() {
  const { id } = useParams();
  const isNew = id === undefined;
  usePageMeta({ title: isNew ? T.newTitle : T.editTitle, crumbs: [...T.crumbs, isNew ? T.newTitle : T.editTitle] });
  const q = useGet<ApplymentDetail>(isNew ? null : `/applyments/${id}`, undefined, { staleTime: Infinity });
  if (isNew) return <NewForm />;
  return <Async query={q}>{(d) => <EditForm d={d} />}</Async>;
}

function NewForm() {
  const navigate = useNavigate();
  const invalidate = useInvalidate();
  const [mid, setMid] = useState('');
  const [channelId, setChannelId] = useState('');
  const channels = useGet<{ items: ApplyChannel[] }>('/apply-channels');
  const merchant = useGet<MerchantBrief>(mid.length >= 3 ? `/merchants/${mid}` : null, undefined, { staleTime: 60_000 });
  const enabled = (channels.data?.items ?? []).filter((c) => c.status === 1).sort((a, b) => a.sort - b.sort || a.id - b.id);
  const m = merchant.data?.merchant;
  const ready = Boolean(mid && channelId);

  return (
    <>
      <DetailHead back="/applyments" backLabel={T.back} title={T.newTitle} sub={T.targetSub} />
      <Card title={T.target}>
        <div className="ad-form-grid">
          <FormField
            label={T.merchant}
            required
            help={m ? T.merchantOk(`${m.id} ${m.email ? maskEmail(m.email) : (m.site_url ?? '')}`) : merchant.isError ? T.lookupFail(errorMessage(merchant.error)) : undefined}
          >
            <Input value={mid} inputMode="numeric" placeholder={T.merchantPh} onValueChange={(v) => setMid(digits(v))} suffix={m ? <Tag tone={m.status === 1 ? 'success' : 'warning'} plain>{m.status === 1 ? '正常' : '非正常'}</Tag> : undefined} />
          </FormField>
          <FormField label={T.channel} required error={channels.data && enabled.length === 0 ? T.noChannel : undefined}>
            <Select value={channelId || undefined} placeholder={T.channelPh} options={enabled.map((c) => ({ value: String(c.id), label: `${c.name}（${c.plugin_title || c.plugin}）` }))} onChange={setChannelId} />
          </FormField>
        </div>
      </Card>
      <Card title={T.form}>
        {ready ? (
          <ApplyEditor
            key={`${mid}-${channelId}`}
            channelId={Number(channelId)}
            merchantId={Number(mid)}
            onSaved={(id, submitted) => {
              invalidate('/applyments');
              // 草稿保存后留在当前页继续填写（之后的保存会更新同一份草稿）
              if (submitted) navigate(`/applyments/${id}`, { replace: true });
            }}
            extraActions={
              <ButtonLink to="/applyments" variant="text">
                {T.cancel}
              </ButtonLink>
            }
          />
        ) : (
          <p className="ad-hint">{T.formHint}</p>
        )}
      </Card>
    </>
  );
}

function EditForm({ d }: { d: ApplymentDetail }) {
  const navigate = useNavigate();
  const invalidate = useInvalidate();
  const a = d.applyment;
  const editable = !a.submitting && (a.status === 0 || a.status === 5);
  return (
    <>
      <DetailHead back={`/applyments/${a.id}`} backLabel={T.backDetail} title={T.editTitle} sub={T.editSub(a.apply_no, a.merchant_id)} />
      <Card title={a.apply_channel_name}>
        {!editable ? (
          <Alert tone="warning">{T.notEditable}</Alert>
        ) : (
          <>
          {a.status === 5 && <ApplyExtView a={a} form={d.form} />}
          <ApplyEditor
            channelId={a.apply_channel_id}
            applymentId={a.id}
            merchantId={a.merchant_id}
            mchType={a.mch_type}
            onSaved={(_, submitted) => {
              invalidate('/applyments');
              if (submitted) navigate(`/applyments/${a.id}`, { replace: true });
            }}
            extraActions={
              <ButtonLink to={`/applyments/${a.id}`} variant="text">
                {T.cancel}
              </ButtonLink>
            }
          />
          </>
        )}
      </Card>
    </>
  );
}
