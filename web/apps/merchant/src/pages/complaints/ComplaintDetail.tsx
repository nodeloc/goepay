import { Alert, Avatar, Button, Card, Descriptions, Empty, FormField, Money, StatusBadge, Tag, TextLink, Textarea, confirm, errorMessage, formatTime, maskPhone, statusMeta, toast, useApi, usePageMeta } from '@goepay/ui';
import { useQueryClient } from '@tanstack/react-query';
import { useState, type FormEvent } from 'react';
import { useParams } from 'react-router';
import { Async } from '../../components/Async';
import { DetailHead } from '../../components/DetailHead';
import { Masked } from '../../components/Masked';
import { useGet, useInvalidate } from '../../lib/query';
import type { ComplaintDetail as Detail } from '../../types';

const T = {
  title: '投诉详情',
  crumbs: ['交易管理', '交易投诉', '投诉详情'],
  back: '返回投诉列表',
  untitled: (id: number) => `投诉 #${id}`,
  createdAt: (t: string) => `投诉于 ${t}`,
  finish: '标记为已完成',
  finishTitle: '把这条投诉标记为处理完成？',
  finishContent: '完成状态会同步到上游支付通道，之后不能再回复。',
  finishDone: '投诉已标记为处理完成',
  info: '投诉信息',
  thirdId: '上游投诉单号',
  tradeNo: '关联订单',
  kind: '投诉类型',
  amount: '涉及金额',
  phone: '投诉人联系方式',
  status: '状态',
  created: '投诉时间',
  updated: '最近更新',
  content: '投诉内容',
  timeline: '协商记录',
  timelineEmpty: '还没有协商记录',
  images: (n: number) => `图片 ${n}`,
  reply: '回复投诉人',
  replyPlaceholder: '说明处理方案或进展，最多 1000 个字',
  replyRequired: '请输入回复内容',
  replyTooLong: '回复内容不能超过 1000 个字',
  send: '发送回复',
  replied: '回复已发送',
  cannotReply: '这条投诉所在的支付通道不支持在线处理，请到对应支付平台的商户后台回复。',
  finished: '投诉已处理完成，不能再回复。',
  count: (n: number) => `${n} / 1000`,
};

const MAX = 1000;

/** 投诉详情：信息、协商记录、回复与完结（GET /complaints/{id}，POST reply / finish）。 */
export default function ComplaintDetailPage() {
  const { id = '' } = useParams();
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const q = useGet<Detail>(`/complaints/${encodeURIComponent(id)}`);
  return <Async query={q}>{(d) => <View key={d.complaint.id} detail={d} />}</Async>;
}

function View({ detail }: { detail: Detail }) {
  const api = useApi();
  const qc = useQueryClient();
  const invalidate = useInvalidate();
  const { complaint: c, replies, can_reply } = detail;
  const [text, setText] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [formError, setFormError] = useState<string | null>(null);
  const [sending, setSending] = useState(false);
  const [finishing, setFinishing] = useState(false);
  const path = `/complaints/${c.id}`;

  const apply = (next: Detail) => {
    qc.setQueryData([api.base, path, null], next);
    invalidate('/complaints', '/overview');
  };

  const send = async (e: FormEvent) => {
    e.preventDefault();
    if (sending) return;
    const content = text.trim();
    const len = Array.from(content).length;
    setFormError(null);
    if (!content) return setError(T.replyRequired);
    if (len > MAX) return setError(T.replyTooLong);
    setError(null);
    setSending(true);
    try {
      apply(await api.post<Detail>(`${path}/reply`, { content }));
      setText('');
      toast.success(T.replied);
    } catch (err) {
      setFormError(errorMessage(err));
    } finally {
      setSending(false);
    }
  };

  const finish = async () => {
    if (finishing) return;
    if (!(await confirm({ title: T.finishTitle, content: T.finishContent, confirmText: T.finish }))) return;
    setFinishing(true);
    try {
      apply(await api.post<Detail>(`${path}/finish`, {}));
      toast.success(T.finishDone);
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setFinishing(false);
    }
  };

  return (
    <>
      <DetailHead
        backTo="/complaints"
        backLabel={T.back}
        title={c.title || T.untitled(c.id)}
        tags={
          <>
            <StatusBadge kind="complaint" value={c.status} />
            {c.kind && (
              <Tag tone="neutral" plain>
                {c.kind}
              </Tag>
            )}
          </>
        }
        sub={T.createdAt(formatTime(c.created_at))}
        actions={
          can_reply && (
            <Button icon="check-circle" loading={finishing} onClick={() => void finish()}>
              {T.finish}
            </Button>
          )
        }
      />

      <div className="mc-cols">
        <div className="mc-col-main">
          <Card title={T.content}>
            <p className="mc-timeline-text">{c.content || '-'}</p>
          </Card>

          <Card title={T.timeline}>
            {replies.length === 0 ? (
              <Empty>{T.timelineEmpty}</Empty>
            ) : (
              <ol className="mc-timeline">
                {replies.map((r) => {
                  const meta = statusMeta('complaintAuthor', r.author_type);
                  // 系统与商户自己的记录只显示角色名（author 是商户号等内部值）；平台、投诉人显示具体名称并附角色标签
                  const who = r.author_type === 0 || r.author_type === 2 ? meta.label : r.author || meta.label;
                  return (
                    <li key={r.id}>
                      <Avatar name={meta.label} />
                      <div className="mc-timeline-body">
                        <div className="mc-timeline-meta">
                          <b>{who}</b>
                          {who !== meta.label && (
                            <Tag tone={meta.tone} plain>
                              {meta.label}
                            </Tag>
                          )}
                          <time dateTime={r.created_at}>{formatTime(r.created_at)}</time>
                        </div>
                        <p className="mc-timeline-text">{r.content}</p>
                        {r.images.length > 0 && (
                          <div className="mc-timeline-imgs">
                            {r.images.map((src, i) => (
                              <a key={src} className="pa-link" href={src} target="_blank" rel="noopener noreferrer">
                                {T.images(i + 1)}
                              </a>
                            ))}
                          </div>
                        )}
                      </div>
                    </li>
                  );
                })}
              </ol>
            )}
          </Card>

          <Card title={T.reply}>
            {can_reply ? (
              <form className="mc-form" onSubmit={send} noValidate>
                <FormField error={error} help={T.count(Array.from(text).length)}>
                  <Textarea name="content" rows={4} aria-label={T.reply} placeholder={T.replyPlaceholder} value={text} onValueChange={setText} />
                </FormField>
                {formError && <Alert tone="danger">{formError}</Alert>}
                <div className="mc-form-actions">
                  <Button type="submit" variant="primary" icon="send" loading={sending}>
                    {T.send}
                  </Button>
                </div>
              </form>
            ) : (
              <Alert tone="info">{c.status === 2 ? T.finished : T.cannotReply}</Alert>
            )}
          </Card>
        </div>

        <div className="mc-col-side">
          <Card title={T.info}>
            <Descriptions
              items={[
                { label: T.status, value: <StatusBadge kind="complaint" value={c.status} /> },
                { label: T.kind, value: c.kind || '-' },
                { label: T.amount, value: <Money value={c.amount} /> },
                {
                  label: T.tradeNo,
                  value: c.trade_no ? (
                    <TextLink to={`/orders/${c.trade_no}`} mono>
                      {c.trade_no}
                    </TextLink>
                  ) : (
                    '-'
                  ),
                },
                { label: T.thirdId, value: c.third_id || '-', mono: true },
                { label: T.phone, value: <Masked value={c.phone} mask={maskPhone} label={T.phone} mono /> },
                { label: T.created, value: formatTime(c.created_at) },
                { label: T.updated, value: formatTime(c.updated_at) },
              ]}
            />
          </Card>
        </div>
      </div>
    </>
  );
}
