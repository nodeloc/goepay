import {
  Alert,
  ApplyExtView,
  ApplyInfoView,
  ApplyOperations,
  ApplyStatusTag,
  Button,
  ButtonLink,
  Card,
  Descriptions,
  SignLink,
  Tag,
  applyActions,
  applyEditable,
  applyQueryable,
  formatMoney,
  formatTime,
  useApi,
  usePageMeta,
  type ApplymentDetail,
} from '@goepay/ui';
import { useState } from 'react';
import { flushSync } from 'react-dom';
import { useNavigate, useParams } from 'react-router';
import { Async } from '../../components/Async';
import { DetailHead } from '../../components/DetailHead';
import { useSensitive } from '../../components/useSensitive';
import { useGet, useInvalidate } from '../../lib/query';

const T = {
  title: '进件详情',
  crumbs: ['商户进件', '我的进件', '进件详情'],
  back: '返回我的进件',
  copy: '复制申请单号',
  basic: '申请信息',
  audit: '审核信息',
  sign: '签约 / 授权',
  info: '申请资料',
  channel: '进件渠道',
  mchType: '主体类型',
  mchName: '主体名称',
  thirdId: '上游申请单号',
  subMchid: '子商户号',
  status: '状态',
  fee: '进件费',
  paid: '已扣费',
  unpaid: '未扣费',
  free: '免费',
  payStatus: '支付状态',
  payOn: '已开启',
  payOff: '已关闭',
  refreshAt: '最近查询',
  created: '创建时间',
  updated: '更新时间',
  query: '查询进度',
  edit: '修改资料',
  submit: '提交审核',
  payEnable: '开启支付',
  payDisable: '关闭支付',
  del: '删除',
  submitting: '已提交上游，结果确认中。稍后可点「查询进度」获取最新结果。',
  rejected: '申请被驳回：请按下方的驳回原因修改资料后重新提交（不再收取进件费）。',
  draft: '这是一份草稿，尚未提交审核。',
  done: '进件已完成，平台已为你配置收款通道。',
  meta: (ch: string, t: string) => `${ch} · 创建于 ${t}`,
};

export default function RecordDetail() {
  const { id } = useParams();
  usePageMeta({ title: `${T.title} #${id}`, crumbs: T.crumbs });
  const [gone, setGone] = useState(false);
  const q = useGet<ApplymentDetail>(`/applyments/${id}`, undefined, { enabled: !gone });
  return <Async query={q}>{(d) => <View d={d} onDeleted={() => flushSync(() => setGone(true))} />}</Async>;
}

function View({ d, onDeleted }: { d: ApplymentDetail; onDeleted: () => void }) {
  const api = useApi();
  const navigate = useNavigate();
  const invalidate = useInvalidate();
  const a = d.applyment;
  const [busy, setBusy] = useState<string | null>(null);
  const [authorize, dialog] = useSensitive();
  const reload = () => invalidate('/applyments');
  const act = (key: string, fn: () => Promise<boolean>, after?: () => void) => {
    setBusy(key);
    void fn().then((ok) => {
      setBusy(null);
      if (!ok) return;
      if (after) after();
      else reload();
    });
  };
  const editable = applyEditable(a.status, a.submitting);
  const deletable = a.status === 0 || a.status === 6;
  const canPay = a.status === 4 && a.sub_channel_id !== null && a.pay_enabled !== null;
  const notice = a.submitting ? T.submitting : a.status === 5 ? T.rejected : a.status === 0 ? T.draft : a.status === 4 ? T.done : null;
  const tone = a.status === 5 ? 'danger' : a.status === 4 ? 'success' : 'info';

  return (
    <>
      {dialog}
      <DetailHead
        backTo="/applyment/records"
        backLabel={T.back}
        title={a.apply_no}
        mono
        copyLabel={T.copy}
        tags={<ApplyStatusTag a={a} />}
        sub={T.meta(a.apply_channel_name, formatTime(a.created_at))}
        actions={
          <>
            <ApplyOperations a={a} operations={d.operations} onDone={reload} authorize={authorize} />
            {applyQueryable(a.status, a.submitting) && (
              <Button icon="refresh" loading={busy === 'query'} onClick={() => act('query', () => applyActions.query(api, a))}>
                {T.query}
              </Button>
            )}
            {canPay && (
              <Button variant={a.pay_enabled ? 'danger' : 'success'} loading={busy === 'pay'} onClick={() => act('pay', () => applyActions.payStatus(api, a, !a.pay_enabled, authorize))}>
                {a.pay_enabled ? T.payDisable : T.payEnable}
              </Button>
            )}
            {deletable && (
              <Button
                variant="danger"
                icon="trash"
                loading={busy === 'del'}
                onClick={() =>
                  act(
                    'del',
                    () => applyActions.remove(api, a),
                    () => {
                      onDeleted();
                      navigate('/applyment/records', { replace: true });
                      reload();
                    },
                  )
                }
              >
                {T.del}
              </Button>
            )}
            {editable && (
              <>
                <ButtonLink icon="edit" to={`/applyment/records/${a.id}/edit`}>
                  {T.edit}
                </ButtonLink>
                <Button
                  variant="primary"
                  loading={busy === 'submit'}
                  onClick={() =>
                    act(
                      'submit',
                      () => applyActions.submit(api, a, authorize),
                      () => invalidate('/applyments', '/account'),
                    )
                  }
                >
                  {T.submit}
                </Button>
              </>
            )}
          </>
        }
      />
      <div className="mc-cols">
        <div className="mc-col-main">
          {notice && <Alert tone={tone}>{notice}</Alert>}
          {(a.reason || a.ext?.audit_detail?.length || a.ext?.account_validation || a.ext?.legal_validation_url) && (
            <Card title={T.audit}>
              <ApplyExtView a={a} form={d.form} />
            </Card>
          )}
          {a.sign_url && (
            <Card title={T.sign}>
              <SignLink url={a.sign_url} />
            </Card>
          )}
          <Card title={T.info} sub={a.mch_type_text}>
            <ApplyInfoView form={d.form} info={d.info} />
          </Card>
        </div>
        <div className="mc-col-side">
          <Card title={T.basic}>
            <Descriptions
              columns={1}
              items={[
                { label: T.channel, value: a.apply_channel_name },
                { label: T.mchType, value: a.mch_type_text || '-' },
                { label: T.mchName, value: a.mch_name || '-' },
                { label: T.thirdId, value: a.third_id || '-', mono: true },
                { label: T.subMchid, value: a.sub_mchid || '-', mono: true },
                { label: T.status, value: <ApplyStatusTag a={a} /> },
                { label: T.fee, value: Number(a.price) > 0 ? `${formatMoney(a.price)}（${a.paid ? T.paid : T.unpaid}）` : T.free },
                { label: T.payStatus, hidden: a.pay_enabled === null, value: <Tag tone={a.pay_enabled ? 'success' : 'neutral'}>{a.pay_enabled ? T.payOn : T.payOff}</Tag> },
                { label: T.refreshAt, value: formatTime(a.refresh_at) },
                { label: T.created, value: formatTime(a.created_at) },
                { label: T.updated, value: formatTime(a.updated_at) },
              ]}
            />
          </Card>
        </div>
      </div>
    </>
  );
}
