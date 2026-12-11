import {
  Alert,
  Button,
  ButtonLink,
  Chip,
  Descriptions,
  ErrorState,
  FormField,
  Icon,
  Loading,
  Money,
  StatusBadge,
  Textarea,
  confirm,
  cx,
  errorMessage,
  formatTime,
  maskPhone,
  statusLabel,
  toast,
  useApi,
  useSession,
} from '@goepay/ui';
import { useState, type FormEvent } from 'react';
import { Masked, MerchantLink, OrderLink } from '../../components/Bits';
import { P } from '../../lib/perms';
import { useGet, useInvalidate, useSetData } from '../../lib/query';
import type { ComplaintDetail, ComplaintReply } from '../../lib/types';

const T = {
  source: (third: string, channel: string, kind: string) => `${third || '-'} · 来源 ${channel}${kind ? ` · ${kind}` : ''}`,
  order: '关联订单',
  merchant: '商户',
  amount: '投诉金额',
  phone: '联系电话',
  created: '投诉时间',
  updated: '最近更新',
  content: '用户描述',
  noContent: '（无描述）',
  orderBox: '订单信息',
  orderAmount: '订单金额',
  payAmount: '实付',
  refunded: '已退款',
  orderStatus: '订单状态',
  paidAt: '支付时间',
  noOrder: '关联订单不存在（可能尚未导入或已被清理）',
  replies: '处理记录',
  noReplies: '还没有回复',
  replyLabel: '回复用户',
  replyPh: '说明处理结果，回复会提交到上游，用户可在支付凭证页看到',
  images: '图片链接（可选）',
  imagesPh: '每行一个图片地址，最多 9 张',
  imagesHelp: '需是上游可访问的 https 地址',
  tooMany: '图片最多 9 张',
  badUrl: '图片地址需以 http:// 或 https:// 开头',
  needContent: '请填写回复内容',
  submit: '提交回复',
  replied: '已回复',
  complete: '标记处理完成',
  completeTitle: '标记投诉处理完成？',
  completeBody: '会通知上游该投诉已处理完毕，之后不能再回复。',
  completed: '已标记处理完成',
  toOrder: '去订单处理退款 / 冻结',
  cannotHandle: '所属通道已关闭、已删除或其插件不支持在线处理投诉，这里只能查看记录；请开启通道后处理，或到上游商户平台处理。',
  done: '投诉已处理完成，不能再回复。',
  noPerm: '你没有处理投诉的权限，只能查看。',
};

const MAX = 1000;

export function ComplaintPanel({ id }: { id: string }) {
  const q = useGet<ComplaintDetail>(`/complaints/${id}`);
  if (q.data) return <Detail d={q.data} />;
  if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  return <Loading />;
}

function replyTone(t: number): string {
  if (t === 3) return 'cp-box';
  if (t === 1) return 'cp-box cp-box--platform';
  return 'cp-box cp-box--line';
}

function Detail({ d }: { d: ComplaintDetail }) {
  const api = useApi();
  const { can } = useSession();
  const invalidate = useInvalidate();
  const setData = useSetData();
  const c = d.complaint;
  const operable = can(P.complaintOperate);
  const [content, setContent] = useState('');
  const [images, setImages] = useState('');
  const [errors, setErrors] = useState<{ content?: string; images?: string }>({});
  const [busy, setBusy] = useState<'reply' | 'complete' | null>(null);

  const after = (nd: ComplaintDetail) => {
    setData(`/complaints/${c.id}`, nd);
    invalidate('/complaints', '/badges');
  };

  const reply = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    const imgs = images
      .split('\n')
      .map((s) => s.trim())
      .filter(Boolean);
    const errs: typeof errors = {};
    if (!content.trim()) errs.content = T.needContent;
    if (imgs.length > 9) errs.images = T.tooMany;
    else if (imgs.some((u) => !/^https?:\/\//i.test(u))) errs.images = T.badUrl;
    setErrors(errs);
    if (errs.content || errs.images) return;
    setBusy('reply');
    try {
      const nd = await api.post<ComplaintDetail>(`/complaints/${c.id}/reply`, { content: content.trim(), images: imgs });
      toast.success(T.replied);
      setContent('');
      setImages('');
      after(nd);
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusy(null);
    }
  };

  const complete = async () => {
    if (!(await confirm({ title: T.completeTitle, content: T.completeBody, confirmText: T.complete }))) return;
    setBusy('complete');
    try {
      const nd = await api.post<ComplaintDetail>(`/complaints/${c.id}/complete`);
      toast.success(T.completed);
      after(nd);
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusy(null);
    }
  };

  const o = c.order;
  return (
    <>
      <div className="pa-card-head">
        <div>
          <h2 className="pa-card-title">{c.title || c.kind || `#${c.id}`}</h2>
          <p className="pa-card-sub pa-mono">{T.source(c.third_id, c.channel_name ? `${c.channel_name}（${c.plugin}）` : `#${c.channel_id}`, c.kind)}</p>
        </div>
        <div className="pa-card-tools">
          <StatusBadge kind="complaint" value={c.status} />
        </div>
      </div>
      <Descriptions
        columns={2}
        items={[
          { label: T.order, value: <OrderLink tradeNo={c.trade_no} /> },
          { label: T.merchant, value: <MerchantLink id={c.merchant_id} name={d.merchant_name} /> },
          { label: T.amount, value: <Money value={c.amount} plain /> },
          { label: T.phone, value: <Masked value={c.phone} mask={maskPhone} mono /> },
          { label: T.created, value: <span className="pa-num">{formatTime(c.created_at)}</span> },
          { label: T.updated, value: <span className="pa-num">{formatTime(c.updated_at)}</span> },
        ]}
      />
      <div className="cp-box">
        <span>{T.content}</span>
        <p>{c.content || T.noContent}</p>
      </div>
      <div className="cp-box cp-box--line">
        <span>{T.orderBox}</span>
        {o ? (
          <div className="cp-order">
            <span>
              <small>{T.orderAmount}</small>
              <Money value={o.amount} plain />
            </span>
            <span>
              <small>{T.payAmount}</small>
              <Money value={o.pay_amount} plain />
            </span>
            <span>
              <small>{T.refunded}</small>
              <Money value={o.refunded} plain />
            </span>
            <span>
              <small>{T.orderStatus}</small>
              <StatusBadge kind="order" value={o.status} />
            </span>
            <span>
              <small>{T.paidAt}</small>
              <span className="pa-num">{formatTime(o.paid_at)}</span>
            </span>
            <ButtonLink size="sm" to={`/orders/${o.trade_no}`} iconRight="chevron-right" style={{ marginLeft: 'auto' }}>
              {T.toOrder}
            </ButtonLink>
          </div>
        ) : (
          <p>{T.noOrder}</p>
        )}
      </div>

      <div className="gp-stack" style={{ gap: 12 }}>
        <h3 className="pa-card-title" style={{ fontSize: 14 }}>
          {T.replies}
        </h3>
        {(c.replies ?? []).length === 0 ? (
          <p className="ad-hint">{T.noReplies}</p>
        ) : (
          <div className="cp-replies">
            {c.replies.map((r) => (
              <ReplyBox key={r.id} r={r} />
            ))}
          </div>
        )}
      </div>

      {c.status === 2 ? <Alert tone="success">{T.done}</Alert> : !c.can_handle && <Alert tone="info">{T.cannotHandle}</Alert>}
      {!operable && d.actions.reply && <Alert tone="info">{T.noPerm}</Alert>}

      {operable && d.actions.reply && (
        <form className="cp-reply-form" onSubmit={reply} noValidate>
          <FormField label={T.replyLabel} required error={errors.content}>
            <Textarea value={content} rows={3} maxLength={MAX} placeholder={T.replyPh} onValueChange={setContent} />
          </FormField>
          <span className="cp-counter" aria-live="polite">
            {content.length} / {MAX}
          </span>
          <FormField label={T.images} error={errors.images} help={T.imagesHelp}>
            <Textarea value={images} rows={2} mono placeholder={T.imagesPh} onValueChange={setImages} />
          </FormField>
          <div className="cp-actions">
            <Button type="submit" variant="primary" loading={busy === 'reply'} disabled={busy === 'complete'}>
              {T.submit}
            </Button>
            {o && <ButtonLink to={`/orders/${o.trade_no}`}>{T.toOrder}</ButtonLink>}
            {d.actions.complete && (
              <Button className="cp-end" variant="danger" loading={busy === 'complete'} disabled={busy === 'reply'} onClick={() => void complete()}>
                {T.complete}
              </Button>
            )}
          </div>
        </form>
      )}
      {operable && !d.actions.reply && d.actions.complete && (
        <div className="cp-actions">
          <Button className="cp-end" variant="danger" loading={busy === 'complete'} onClick={() => void complete()}>
            {T.complete}
          </Button>
        </div>
      )}
    </>
  );
}

function ReplyBox({ r }: { r: ComplaintReply }) {
  return (
    <div className={cx(replyTone(r.author_type))}>
      <span>
        <b>{statusLabel('complaintAuthor', r.author_type)}</b>
        {r.author && <span>{r.author}</span>}
        <span className="pa-num">{formatTime(r.created_at)}</span>
      </span>
      <p>{r.content}</p>
      {r.images && r.images.length > 0 && (
        <span className="cp-imgs">
          {r.images.map((u, i) => (
            <a key={i} href={u} target="_blank" rel="noopener noreferrer" style={{ textDecoration: 'none' }}>
              <Chip>
                <Icon name="file" size={12} />
                图片 {i + 1}
              </Chip>
            </a>
          ))}
        </span>
      )}
    </div>
  );
}
