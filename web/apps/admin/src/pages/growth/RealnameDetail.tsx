import { Alert, Button, Can, Card, Descriptions, Tag, TextLink, confirm, errorMessage, formatTime, toast, useApi, usePageMeta, useSession } from '@goepay/ui';
import { useState } from 'react';
import { useParams } from 'react-router';
import { MerchantLink } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { Async, Columns, DetailHead } from '../../components/Layout';
import type { MerchantGrowth, Realname } from '../../lib/ext-types';
import { REALNAME_TONE, optLabel, useGrowthDict } from '../../lib/ext';
import { P } from '../../lib/perms';
import { useGet, useInvalidate } from '../../lib/query';

const T = {
  title: '实名审核',
  crumbs: ['商户管理', '实名审核', '申请详情'],
  back: '返回实名审核',
  heading: (id: number) => `实名申请 #${id}`,
  sub: (m: string, at: string) => `商户 ${m} · 提交于 ${at}`,
  info: '申请资料',
  merchant: '商户',
  kind: '认证类型',
  name: '姓名',
  idType: '证件类型',
  idNo: '证件号',
  corpName: '企业名称',
  corpNo: '统一社会信用代码',
  status: '状态',
  reason: '驳回 / 处理原因',
  reviewer: '审核人',
  reviewedAt: '审核时间',
  created: '提交时间',
  reveal: '查看完整',
  revealTitle: '查看完整证件号',
  revealDesc: '完整证件号属于敏感信息：需要验证你的登录密码，每次查看都会记入操作日志。',
  password: '你的登录密码',
  hide: '隐藏',
  approve: '通过',
  reject: '驳回',
  approveTitle: '通过这条实名申请？',
  approveBody: '通过后该商户原先生效的实名自动失效，并立即重新检查收款 / 结算限制。',
  approved: '已通过',
  rejectTitle: '驳回实名申请',
  rejectReason: '驳回原因',
  rejectHelp: '商户可以看到这段原因',
  rejected: '已驳回',
  sameId: (n: number) => `已有 ${n} 个其它商户使用同一证件号通过了实名，请留意是否一人多户。`,
  merchantState: '该商户的实名状态',
  verified: '已实名',
  unverified: '未实名',
  current: '当前生效',
  none: '无',
  exempt: '后台豁免',
  pendingNote: '待审核的申请可以通过或驳回；审核结果会通知商户（若商户订阅了实名审核通知）。',
};

export default function RealnameDetail() {
  const { id = '' } = useParams();
  usePageMeta({ title: `${T.title} #${id}`, crumbs: T.crumbs });
  const q = useGet<Realname>(`/realname/${id}`);
  return <Async query={q}>{(d) => <View r={d} />}</Async>;
}

function View({ r }: { r: Realname }) {
  const api = useApi();
  const gd = useGrowthDict();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const canReview = can(P.realnameReview);
  const growth = useGet<MerchantGrowth>(can(P.merchantView) ? `/merchants/${r.merchant_id}/growth` : null).data;
  const [full, setFull] = useState<{ id_no: string; corp_no: string } | null>(null);
  const refresh = () => invalidate('/realname', '/growth', '/merchants');

  const reveal = async () => {
    const res = await formDialog<{ id_no: string; corp_no: string }>({
      title: T.revealTitle,
      description: T.revealDesc,
      submitText: T.reveal,
      fields: [{ name: 'password', label: T.password, type: 'password', required: true }],
      onSubmit: (v) => api.post<{ id_no: string; corp_no: string }>(`/realname/${r.id}/reveal`, { password: v.password }),
    });
    if (res) setFull(res);
  };
  const approve = async () => {
    if (!(await confirm({ title: T.approveTitle, content: T.approveBody, confirmText: T.approve }))) return;
    try {
      await api.post(`/realname/${r.id}/approve`);
      toast.success(T.approved);
      refresh();
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };
  const reject = async () => {
    const ok = await formDialog({
      title: T.rejectTitle,
      tone: 'danger',
      submitText: T.reject,
      fields: [{ name: 'reason', label: T.rejectReason, type: 'textarea', required: true, maxLength: 200, rows: 3, help: T.rejectHelp, placeholder: '如：姓名与证件不符' }],
      onSubmit: (v) => api.post(`/realname/${r.id}/reject`, { reason: v.reason }),
    });
    if (ok !== undefined) {
      toast.success(T.rejected);
      refresh();
    }
  };

  const withReveal = (mask: string, plain: string | undefined) => (
    <span className="gp-copy">
      <span className="pa-mono">{full ? plain || mask : mask || '-'}</span>
      {mask && canReview && (
        <Button size="sm" variant="text" onClick={() => (full ? setFull(null) : void reveal())}>
          {full ? T.hide : T.reveal}
        </Button>
      )}
    </span>
  );

  const cur = growth?.realname.current;
  return (
    <>
      <DetailHead
        back="/certifications"
        backLabel={T.back}
        title={T.heading(r.id)}
        tags={
          <>
            <Tag tone={REALNAME_TONE[r.status] ?? 'neutral'}>{r.status_name}</Tag>
            <Tag tone="neutral" plain>
              {r.kind_name}
            </Tag>
          </>
        }
        sub={T.sub(`${r.merchant_id} ${r.merchant_name ?? ''}`.trim(), formatTime(r.created_at))}
        actions={
          r.status === 0 ? (
            <Can perm={P.realnameReview}>
              <Button variant="danger" icon="undo" onClick={() => void reject()}>
                {T.reject}
              </Button>
              <Button variant="primary" icon="check" onClick={() => void approve()}>
                {T.approve}
              </Button>
            </Can>
          ) : undefined
        }
      />
      {(r.same_id_others ?? 0) > 0 && <Alert tone="warning">{T.sameId(r.same_id_others ?? 0)}</Alert>}
      {r.status === 0 && canReview && <Alert tone="info">{T.pendingNote}</Alert>}
      <Columns
        main={
          <Card title={T.info}>
            <Descriptions
              columns={2}
              items={[
                { label: T.merchant, value: <MerchantLink id={r.merchant_id} name={r.merchant_name} /> },
                { label: T.kind, value: r.kind_name },
                { label: T.name, value: r.name || '-', hidden: r.kind === 9 },
                { label: T.idType, value: optLabel(gd?.id_type, r.id_type), hidden: r.kind === 9 },
                { label: T.idNo, value: withReveal(r.id_no_mask, full?.id_no), hidden: r.kind === 9 },
                { label: T.corpName, value: r.corp_name || '-', hidden: r.kind !== 2 },
                { label: T.corpNo, value: withReveal(r.corp_no_mask, full?.corp_no), hidden: r.kind !== 2 },
                { label: T.status, value: <Tag tone={REALNAME_TONE[r.status] ?? 'neutral'}>{r.status_name}</Tag> },
                { label: T.created, value: formatTime(r.created_at) },
                { label: T.reviewer, value: r.reviewer || '-' },
                { label: T.reviewedAt, value: formatTime(r.reviewed_at) },
                { label: T.reason, value: r.reason || '-', wide: true },
              ]}
            />
          </Card>
        }
        side={
          growth ? (
            <Card title={T.merchantState}>
              <Descriptions
                items={[
                  { label: T.merchantState, value: growth.realname.verified ? <Tag tone="success">{T.verified}</Tag> : <Tag tone="warning">{T.unverified}</Tag> },
                  {
                    label: T.current,
                    value: cur ? (
                      cur.id === r.id ? (
                        '本申请'
                      ) : (
                        <TextLink to={`/certifications/${cur.id}`}>
                          #{cur.id} {cur.kind === 9 ? T.exempt : cur.name || cur.corp_name}
                        </TextLink>
                      )
                    ) : (
                      T.none
                    ),
                  },
                ]}
              />
            </Card>
          ) : null
        }
      />
    </>
  );
}
