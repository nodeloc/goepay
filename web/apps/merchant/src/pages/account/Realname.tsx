import { Alert, Button, Card, Descriptions, FormField, Input, Segmented, Select, Skeleton, Tag, confirm, errorMessage, formatTime, toast, useApi, usePageMeta, useSession, type Tone } from '@goepay/ui';
import { useState } from 'react';
import { RestrictedAlert } from '../../components/RestrictedAlert';
import { SensitiveDialog } from '../../components/SensitiveDialog';
import { useGet, useInvalidate } from '../../lib/query';
import type { Realname as RealnameItem, RealnameState } from '../../types';

const T = {
  title: '实名认证',
  crumbs: ['账户设置', '实名认证'],
  closed: '平台暂未开放实名认证。',
  status: '认证状态',
  verified: '已实名',
  unverified: '未实名',
  requirePay: '平台要求完成实名认证后才能收款。',
  requireSettle: '平台要求完成实名认证后才能结算、代付和站内转账。',
  current: '当前生效的认证',
  latest: '最近一次申请',
  kind: '认证类型',
  name: '姓名',
  legal: '法定代表人 / 经办人',
  idType: '证件类型',
  idNo: '证件号码',
  corpName: '企业名称',
  corpNo: '统一社会信用代码',
  submitted: '提交时间',
  reviewed: '审核时间',
  reason: '驳回原因',
  pendingNote: '资料已提交，平台审核中。审核结果会通过站内消息通知（若已订阅「实名认证审核结果」）。',
  rejectedNote: '申请被驳回，请根据原因修改后重新提交。',
  withdraw: '撤回申请',
  withdrawTitle: '撤回这次实名申请？',
  withdrawContent: '撤回后可以修改资料重新提交。',
  withdrawn: '已撤回',
  reapply: '重新认证',
  upgrade: '升级为企业认证',
  formTitle: '提交实名资料',
  formSub: '平台人工审核，只需填写文字资料，不上传证件照片；证件号加密保存。',
  personal: '个人认证',
  corp: '企业认证',
  idTypes: [
    { value: 1, label: '居民身份证' },
    { value: 2, label: '护照' },
    { value: 3, label: '其它证件' },
  ],
  nameRequired: '请输入姓名',
  idRequired: '请输入证件号码',
  idInvalid: '身份证号码不正确（18 位，最后一位可以是 X）',
  otherInvalid: '证件号码应为 5–30 位字母或数字',
  corpNameRequired: '请输入企业名称',
  corpNoInvalid: '请输入 18 位统一社会信用代码或 15 位注册号',
  submit: '提交审核',
  cancel: '取消',
  confirmTitle: '提交实名资料',
  confirmNote: '请确认资料真实有效。审核期间不能再次提交。',
  done: '已提交，请等待平台审核',
};

const STATUS_TONE: Record<number, Tone> = { 0: 'warning', 1: 'success', 2: 'danger', 3: 'neutral', 4: 'neutral' };

/** 实名认证（13.5）：状态、当前与最近一次申请（驳回原因）、提交、撤回。 */
export default function Realname() {
  usePageMeta({ title: T.title, crumbs: T.crumbs });
  const api = useApi();
  const invalidate = useInvalidate();
  const q = useGet<RealnameState>('/realname');
  const s = q.data;
  const [formOpen, setFormOpen] = useState(false);

  if (q.isError) return <Alert tone="danger">{errorMessage(q.error)}</Alert>;
  if (!s) return <Skeleton height={240} />;

  const latest = s.latest;
  const pending = latest?.status === 0;
  const showLatest = latest && (!s.current || latest.id !== s.current.id);
  // 没有生效的实名、也没有待审核的申请时直接展示表单；已实名的需要点「重新认证」
  const showForm = s.open && !pending && (formOpen || !s.verified);

  const withdraw = async () => {
    if (!(await confirm({ title: T.withdrawTitle, content: T.withdrawContent, confirmText: T.withdraw, tone: 'danger' }))) return;
    try {
      await api.post('/realname/withdraw', {});
      toast.success(T.withdrawn);
      invalidate('/realname');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  return (
    <>
      <RestrictedAlert items={s.restricted} here="realname" />
      {!s.open && <Alert tone="info">{T.closed}</Alert>}
      {!s.verified && s.require_pay && <Alert tone="warning">{T.requirePay}</Alert>}
      {!s.verified && s.require_settle && <Alert tone="warning">{T.requireSettle}</Alert>}

      <Card
        title={T.status}
        tools={
          <span className="mc-form-actions">
            <Tag tone={s.verified ? 'success' : 'warning'}>{s.verified ? T.verified : T.unverified}</Tag>
            {s.open && s.verified && !pending && !formOpen && (
              <Button size="sm" onClick={() => setFormOpen(true)}>
                {s.current?.kind === 1 && s.corp_open ? T.upgrade : T.reapply}
              </Button>
            )}
          </span>
        }
      >
        {s.current ? <Item item={s.current} title={T.current} /> : !latest && <p className="mc-hint">{T.unverified}</p>}
        {showLatest && latest && (
          <>
            {latest.status === 0 && <Alert tone="info" action={<Button size="sm" onClick={() => void withdraw()}>{T.withdraw}</Button>}>{T.pendingNote}</Alert>}
            {latest.status === 2 && (
              <Alert tone="danger" title={T.rejectedNote}>
                {T.reason}：{latest.reason || '-'}
              </Alert>
            )}
            <Item item={latest} title={T.latest} />
          </>
        )}
      </Card>

      {showForm && <SubmitForm state={s} onCancel={s.verified ? () => setFormOpen(false) : undefined} onDone={() => setFormOpen(false)} />}
    </>
  );
}

function Item({ item, title }: { item: RealnameItem; title: string }) {
  const corp = item.kind === 2;
  return (
    <section className="mc-form" aria-label={title}>
      <h4 className="mc-subtitle">
        {title}
        <Tag tone={STATUS_TONE[item.status] ?? 'neutral'}>{item.status_name}</Tag>
      </h4>
      <Descriptions
        columns={2}
        items={[
          { label: T.kind, value: item.kind_name },
          { label: T.corpName, value: item.corp_name || '-', hidden: !corp },
          { label: T.corpNo, value: item.corp_no_mask || '-', mono: true, hidden: !corp },
          { label: corp ? T.legal : T.name, value: item.name, hidden: item.kind === 9 },
          { label: T.idType, value: T.idTypes.find((t) => t.value === item.id_type)?.label ?? '-', hidden: item.kind === 9 },
          { label: T.idNo, value: item.id_no_mask || '-', mono: true, hidden: item.kind === 9 },
          { label: T.submitted, value: formatTime(item.created_at) },
          { label: T.reviewed, value: formatTime(item.reviewed_at), hidden: !item.reviewed_at },
          { label: T.reason, value: item.reason, hidden: !item.reason || item.status !== 2, wide: true },
        ]}
      />
    </section>
  );
}

/** 18 位居民身份证：格式、出生日期与校验位。 */
function validIDCard(v: string): boolean {
  if (!/^\d{17}[\dXx]$/.test(v)) return false;
  const y = Number(v.slice(6, 10));
  const m = Number(v.slice(10, 12));
  const d = Number(v.slice(12, 14));
  const dt = new Date(Date.UTC(y, m - 1, d));
  if (y < 1900 || dt.getUTCMonth() !== m - 1 || dt.getUTCDate() !== d || dt.getTime() > Date.now()) return false;
  const w = [7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2];
  const sum = w.reduce((acc, x, i) => acc + x * Number(v[i]), 0);
  return '10X98765432'[sum % 11] === v[17].toUpperCase();
}

type Errors = Partial<Record<'name' | 'id_no' | 'corp_name' | 'corp_no', string>>;

function SubmitForm({ state, onCancel, onDone }: { state: RealnameState; onCancel?: () => void; onDone: () => void }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { refresh } = useSession();
  const [kind, setKind] = useState<1 | 2>(state.current?.kind === 1 && state.corp_open ? 2 : 1);
  const [name, setName] = useState('');
  const [idType, setIdType] = useState(1);
  const [idNo, setIdNo] = useState('');
  const [corpName, setCorpName] = useState('');
  const [corpNo, setCorpNo] = useState('');
  const [errors, setErrors] = useState<Errors>({});
  const [confirmOpen, setConfirmOpen] = useState(false);

  const validate = () => {
    const fe: Errors = {};
    if (!name.trim()) fe.name = T.nameRequired;
    const id = idNo.trim();
    if (!id) fe.id_no = T.idRequired;
    else if (idType === 1 && !validIDCard(id)) fe.id_no = T.idInvalid;
    else if (idType !== 1 && !/^[A-Za-z0-9]{5,30}$/.test(id)) fe.id_no = T.otherInvalid;
    if (kind === 2) {
      if (!corpName.trim()) fe.corp_name = T.corpNameRequired;
      if (!/^[0-9A-Za-z]{18}$|^\d{15}$/.test(corpNo.trim())) fe.corp_no = T.corpNoInvalid;
    }
    setErrors(fe);
    return Object.keys(fe).length === 0;
  };

  const submit = async (password: string) => {
    await api.post('/realname', {
      kind,
      name: name.trim(),
      id_type: idType,
      id_no: idNo.trim().toUpperCase(),
      corp_name: kind === 2 ? corpName.trim() : '',
      corp_no: kind === 2 ? corpNo.trim().toUpperCase() : '',
      password,
    });
    toast.success(T.done);
    invalidate('/realname');
    void refresh();
    setConfirmOpen(false);
    onDone();
  };

  return (
    <Card title={T.formTitle} sub={T.formSub}>
      <form
        className="mc-form mc-form--narrow"
        noValidate
        onSubmit={(e) => {
          e.preventDefault();
          if (validate()) setConfirmOpen(true);
        }}
      >
        {state.corp_open && (
          <Segmented<1 | 2>
            aria-label={T.kind}
            value={kind}
            onChange={setKind}
            options={[
              { value: 1, label: T.personal },
              { value: 2, label: T.corp },
            ]}
          />
        )}
        {kind === 2 && (
          <>
            <FormField label={T.corpName} required error={errors.corp_name}>
              <Input name="corp_name" autoComplete="organization" maxLength={100} value={corpName} onValueChange={setCorpName} />
            </FormField>
            <FormField label={T.corpNo} required error={errors.corp_no}>
              <Input name="corp_no" autoComplete="off" spellCheck={false} maxLength={18} value={corpNo} onValueChange={(v) => setCorpNo(v.replace(/[^0-9A-Za-z]/g, ''))} />
            </FormField>
          </>
        )}
        <FormField label={kind === 2 ? T.legal : T.name} required error={errors.name}>
          <Input name="realname" autoComplete="name" maxLength={64} value={name} onValueChange={setName} />
        </FormField>
        <FormField label={T.idType} required>
          <Select<number> options={T.idTypes} value={idType} onChange={setIdType} />
        </FormField>
        <FormField label={T.idNo} required error={errors.id_no}>
          <Input name="id_no" autoComplete="off" spellCheck={false} maxLength={30} value={idNo} onValueChange={(v) => setIdNo(v.replace(/[^0-9A-Za-z]/g, ''))} />
        </FormField>
        <div className="mc-form-actions">
          <Button type="submit" variant="primary">
            {T.submit}
          </Button>
          {onCancel && <Button onClick={onCancel}>{T.cancel}</Button>}
        </div>
      </form>
      <SensitiveDialog open={confirmOpen} onClose={() => setConfirmOpen(false)} title={T.confirmTitle} confirmText={T.submit} onSubmit={submit}>
        <p>{T.confirmNote}</p>
      </SensitiveDialog>
    </Card>
  );
}
