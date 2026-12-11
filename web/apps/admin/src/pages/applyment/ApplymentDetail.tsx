import {
  APPLY_STATUS,
  ApplyExtView,
  ApplyInfoView,
  ApplyOperations,
  ApplyStatusTag,
  Button,
  ButtonLink,
  Card,
  Descriptions,
  RowActions,
  SignLink,
  Tag,
  TextLink,
  applyActions,
  applyEditable,
  applyQueryable,
  formatMoney,
  formatTime,
  useApi,
  usePageMeta,
  useSession,
  type ApplymentDetail as Detail,
  type MenuEntry,
} from '@goepay/ui';
import { useState } from 'react';
import { flushSync } from 'react-dom';
import { useNavigate, useParams } from 'react-router';
import { MerchantLink } from '../../components/Bits';
import { formDialog } from '../../components/FormDialog';
import { Async, Columns, DetailHead } from '../../components/Layout';
import { P } from '../../lib/perms';
import { useGet, useInvalidate } from '../../lib/query';

const T = {
  title: '进件详情',
  crumbs: ['进件管理', '进件商户', '进件详情'],
  back: '返回进件列表',
  copy: '复制申请单号',
  basic: '申请信息',
  audit: '审核信息',
  sign: '签约 / 授权',
  info: '申请资料',
  no: '申请单号',
  channel: '进件渠道',
  plugin: '插件',
  merchant: '商户',
  mchType: '主体类型',
  mchName: '主体名称',
  thirdId: '上游申请单号',
  subMchid: '子商户号',
  status: '状态',
  fee: '进件费',
  paid: '已扣费',
  unpaid: '未扣费',
  free: '免费',
  subChannel: '子通道',
  payStatus: '支付状态',
  payOn: '已开启',
  payOff: '已关闭',
  remark: '备注',
  refreshAt: '最近查询',
  created: '创建时间',
  updated: '更新时间',
  query: '查询进度',
  submit: '提交审核',
  edit: '修改资料',
  more: '更多操作',
  setRemark: '修改备注',
  setMerchant: '更换商户',
  setStatus: '修改状态',
  payEnable: '开启支付',
  payDisable: '关闭支付',
  del: '删除',
  submitting: '已提交上游，结果确认中；可点「查询进度」获取最新结果。',
  meta: (ch: string, t: string) => `${ch} · 创建于 ${t}`,
};

export default function ApplymentDetail() {
  const { id } = useParams();
  usePageMeta({ title: `${T.title} #${id}`, crumbs: T.crumbs });
  const [gone, setGone] = useState(false);
  const q = useGet<Detail>(gone ? null : `/applyments/${id}`);
  return <Async query={q}>{(d) => <View d={d} onDeleted={() => flushSync(() => setGone(true))} />}</Async>;
}

function View({ d, onDeleted }: { d: Detail; onDeleted: () => void }) {
  const api = useApi();
  const navigate = useNavigate();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const canOp = can(P.applymentOperate);
  const a = d.applyment;
  const [busy, setBusy] = useState<string | null>(null);
  const reload = () => invalidate('/applyments');

  const act = (key: string, fn: () => Promise<boolean>) => {
    setBusy(key);
    void fn().then((ok) => {
      setBusy(null);
      if (ok) reload();
    });
  };

  const editRemark = () =>
    void formDialog({
      title: T.setRemark,
      fields: [{ name: 'remark', label: T.remark, type: 'textarea', value: a.remark ?? '', maxLength: 500 }],
      onSubmit: (v) => api.put(`/applyments/${a.id}/remark`, { remark: String(v.remark ?? '').trim() }),
    }).then((r) => r !== undefined && reload());

  const changeMerchant = () =>
    void formDialog({
      title: T.setMerchant,
      description: '把这条进件申请转到另一个商户名下；已关联的子通道不会随之迁移，请按需处理。',
      fields: [{ name: 'merchant_id', label: '新商户号', type: 'number', required: true, value: '' }],
      onSubmit: (v) => api.put(`/applyments/${a.id}/merchant`, { merchant_id: Number(v.merchant_id) }),
    }).then((r) => r !== undefined && reload());

  const changeStatus = () =>
    void formDialog({
      title: T.setStatus,
      description: '手工修改状态不会通知上游。改为「已完成」会自动为商户创建子通道；改为「已取消」或「已冻结」会停用已关联的子通道。',
      tone: 'danger',
      fields: [
        { name: 'status', label: '新状态', type: 'select', required: true, value: String(a.status), options: APPLY_STATUS.map((s) => ({ value: String(s.value), label: s.label })) },
        { name: 'reason', label: '原因', type: 'textarea', maxLength: 500, value: a.reason ?? '', visible: (v) => ['5', '6', '7'].includes(String(v.status)) },
      ],
      onSubmit: (v) => {
        const st = Number(v.status);
        return api.put(`/applyments/${a.id}/status`, { status: st, ...([5, 6, 7].includes(st) ? { reason: String(v.reason ?? '').trim() } : {}) });
      },
    }).then((r) => r !== undefined && reload());

  const menu: MenuEntry[] = canOp
    ? [
        { key: 'remark', label: T.setRemark, icon: 'edit', onSelect: editRemark },
        { key: 'merchant', label: T.setMerchant, icon: 'user', onSelect: changeMerchant },
        { key: 'status', label: T.setStatus, icon: 'settings', onSelect: changeStatus },
        ...(a.status === 4 && a.sub_channel_id
          ? [
              a.pay_enabled
                ? { key: 'pay', label: T.payDisable, icon: 'minus' as const, onSelect: () => act('pay', () => applyActions.payStatus(api, a, false)) }
                : { key: 'pay', label: T.payEnable, icon: 'plus' as const, onSelect: () => act('pay', () => applyActions.payStatus(api, a, true)) },
            ]
          : []),
        { type: 'separator', key: 'sep' },
        {
          key: 'del',
          label: T.del,
          icon: 'trash',
          danger: true,
          onSelect: () =>
            void applyActions.remove(api, a).then((ok) => {
              if (!ok) return;
              onDeleted();
              navigate('/applyments', { replace: true });
              reload();
            }),
        },
      ]
    : [];

  const editable = applyEditable(a.status, a.submitting);
  const head = (
    <DetailHead
      back="/applyments"
      backLabel={T.back}
      title={a.apply_no}
      mono
      copyText={a.apply_no}
      copyLabel={T.copy}
      tags={<ApplyStatusTag a={a} />}
      sub={T.meta(a.apply_channel_name, formatTime(a.created_at))}
      actions={
        <>
          <ApplyOperations a={a} operations={canOp ? d.operations : (d.operations ?? []).filter((o) => o.type === 'link')} onDone={reload} />
          {canOp && applyQueryable(a.status, a.submitting) && (
            <Button icon="refresh" loading={busy === 'query'} onClick={() => act('query', () => applyActions.query(api, a))}>
              {T.query}
            </Button>
          )}
          {canOp && editable && (
            <>
              <ButtonLink icon="edit" to={`/applyments/${a.id}/edit`}>
                {T.edit}
              </ButtonLink>
              <Button variant="primary" loading={busy === 'submit'} onClick={() => act('submit', () => applyActions.submit(api, a))}>
                {T.submit}
              </Button>
            </>
          )}
          {menu.length > 0 && <RowActions items={menu} label={T.more} />}
        </>
      }
    />
  );

  const ext = <ApplyExtView a={a} form={d.form} />;
  const main = (
    <>
      {a.submitting && (
        <Card>
          <p className="ad-hint">{T.submitting}</p>
        </Card>
      )}
      {(a.reason || a.ext?.audit_detail?.length || a.ext?.account_validation || a.ext?.legal_validation_url) && <Card title={T.audit}>{ext}</Card>}
      {a.sign_url && (
        <Card title={T.sign}>
          <SignLink url={a.sign_url} />
        </Card>
      )}
      <Card title={T.info} sub={a.mch_type_text}>
        <ApplyInfoView form={d.form} info={d.info} />
      </Card>
    </>
  );

  const side = (
    <Card title={T.basic}>
      <Descriptions
        columns={1}
        items={[
          { label: T.no, value: a.apply_no, mono: true },
          { label: T.channel, value: a.apply_channel_name },
          { label: T.plugin, value: a.plugin, mono: true },
          { label: T.merchant, value: <MerchantLink id={a.merchant_id} name={a.merchant_name} /> },
          { label: T.mchType, value: a.mch_type_text || a.mch_type || '-' },
          { label: T.mchName, value: a.mch_name || '-' },
          { label: T.thirdId, value: a.third_id || '-', mono: true },
          { label: T.subMchid, value: a.sub_mchid || '-', mono: true },
          { label: T.status, value: <ApplyStatusTag a={a} /> },
          { label: T.fee, value: Number(a.price) > 0 ? `${formatMoney(a.price)}（${a.paid ? T.paid : T.unpaid}）` : T.free },
          {
            label: T.subChannel,
            value: a.sub_channel_id ? <TextLink to={`/sub-channels?merchant_id=${a.merchant_id}`}>#{a.sub_channel_id}</TextLink> : '-',
          },
          {
            label: T.payStatus,
            hidden: a.pay_enabled === null,
            value: <Tag tone={a.pay_enabled ? 'success' : 'neutral'}>{a.pay_enabled ? T.payOn : T.payOff}</Tag>,
          },
          { label: T.remark, value: a.remark || '-' },
          { label: T.refreshAt, value: formatTime(a.refresh_at) },
          { label: T.created, value: formatTime(a.created_at) },
          { label: T.updated, value: formatTime(a.updated_at) },
        ]}
      />
    </Card>
  );

  return (
    <>
      {head}
      <Columns main={main} side={side} />
    </>
  );
}
