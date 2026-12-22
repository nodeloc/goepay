import { useState, type ReactNode } from 'react';
import { type ApiClient, errorMessage } from '../api/client';
import { useApi } from '../api/query';
import { Button, ButtonAnchor } from '../components/Button';
import { Alert, CopyButton, Descriptions, Tag, type DescriptionItem } from '../components/Display';
import { Modal, confirm } from '../components/Modal';
import { QRCode } from '../components/QRCode';
import { Table, type Column } from '../components/Table';
import { toast } from '../components/Toast';
import { Icon } from '../icons/Icon';
import { useApplyFileUrl } from './fields';
import { allFields, applyStatusTone, displayValue, fieldVisible, fileIds, indexFields, isDecor } from './schema';
import type { ApplyAuditDetail, ApplyAuthorize, ApplyConfirm, ApplyFormSchema, ApplyInfo, ApplyOperation, Applyment } from './types';

/** 进件状态标签；提交结果确认中时显示「确认中」。 */
export function ApplyStatusTag({ a }: { a: Pick<Applyment, 'status' | 'status_text' | 'submitting'> }) {
  if (a.submitting) return <Tag tone="info">确认中</Tag>;
  return <Tag tone={applyStatusTone(a.status)}>{a.status_text}</Tag>;
}

/** 已上传图片 / 文件的只读展示。 */
export function ApplyFiles({ ids, image, label }: { ids: string[]; image: boolean; label: string }) {
  const url = useApplyFileUrl();
  if (!ids.length) return <span>-</span>;
  return (
    <span className="gp-af-files">
      {ids.map((id) =>
        image ? (
          <a key={id} className="gp-af-thumb gp-af-thumb--sm" href={url(id)} target="_blank" rel="noopener noreferrer" title="查看原图">
            <img src={url(id)} alt={label} loading="lazy" />
          </a>
        ) : (
          <a key={id} className="gp-af-file" href={url(id)} target="_blank" rel="noopener noreferrer">
            <Icon name="file" />
            查看文件
          </a>
        ),
      )}
    </span>
  );
}

/** 表单值的只读展示（按步骤分组；隐藏字段不显示；敏感字段显示后端给的掩码）。 */
export function ApplyInfoView({ form, info }: { form: ApplyFormSchema | null | undefined; info: ApplyInfo | null | undefined }) {
  const data = info ?? {};
  const byKey = indexFields(form);
  const steps = form?.steps ?? [];
  if (!steps.length) {
    const keys = Object.keys(data);
    if (!keys.length) return <p className="gp-af-muted">没有填写信息</p>;
    return <Descriptions items={keys.map((k) => ({ key: k, label: k, value: displayValue({ key: k, label: k, type: 'text' }, data[k]) }))} />;
  }
  return (
    <div className="gp-af-view">
      {steps.map((s, i) => {
        const items: DescriptionItem[] = [];
        for (const f of s.fields ?? []) {
          if (isDecor(f) || !fieldVisible(f, data, byKey)) continue;
          const v = data[f.key];
          const files = fileIds(f, v);
          const isFile = f.type === 'image' || f.type === 'images' || f.type === 'file';
          items.push({
            key: f.key,
            label: f.label,
            value: isFile ? <ApplyFiles ids={files} image={f.type !== 'file'} label={f.label} /> : displayValue(f, v),
            wide: f.type === 'images' || f.type === 'textarea',
          });
        }
        if (!items.length) return null;
        return (
          <section key={i} className="gp-af-view-step">
            {steps.length > 1 && <h4>{s.title}</h4>}
            <Descriptions items={items} columns={2} />
          </section>
        );
      })}
    </div>
  );
}

const VALIDATION_LABELS: Record<string, string> = {
  account_name: '付款户名',
  account_no: '付款账号',
  pay_amount: '汇款金额（元）',
  destination_account_number: '收款卡号',
  destination_account_name: '收款户名',
  destination_account_bank: '开户银行',
  city: '开户省市',
  remark: '备注信息',
  deadline: '截止时间',
};

/** 驳回原因、驳回明细、账户验证信息、法人验证链接。 */
export function ApplyExtView({ a, form }: { a: Applyment; form?: ApplyFormSchema | null }) {
  const ext = a.ext ?? {};
  const audit = ext.audit_detail ?? [];
  const fieldLabel = new Map(allFields(form).map((f) => [f.key, f.label]));
  const cols: Column<ApplyAuditDetail>[] = [
    { key: 'f', title: '字段', render: (r) => r.field_name || (r.field ? (fieldLabel.get(r.field) ?? r.field) : '-') },
    { key: 'r', title: '驳回原因', wrap: true, render: (r) => r.reject_reason || '-' },
  ];
  const av = ext.account_validation && typeof ext.account_validation === 'object' ? Object.entries(ext.account_validation).filter(([, v]) => v !== null && v !== undefined && v !== '') : [];
  const blocks: ReactNode[] = [];
  if (a.reason && (a.status === 5 || a.status === 6 || a.status === 7)) {
    blocks.push(
      <Alert key="reason" tone="danger" title={a.status === 5 ? '驳回原因' : '原因'}>
        {a.reason}
      </Alert>,
    );
  }
  if (audit.length) blocks.push(<Table key="audit" caption="驳回明细" columns={cols} rows={audit} rowKey={(r) => `${r.field ?? ''}-${r.reject_reason ?? ''}`} />);
  if (av.length) {
    blocks.push(
      <div key="av" className="gp-af-view-step">
        <h4>账户验证</h4>
        <Alert tone="warning">请按以下信息，使用申请时填写的结算账户向指定账户汇款完成验证，汇款金额须一致。</Alert>
        <Descriptions items={av.map(([k, v]) => ({ key: k, label: VALIDATION_LABELS[k] ?? k, value: typeof v === 'object' ? JSON.stringify(v) : String(v), mono: /no|number|amount/.test(k) }))} columns={2} />
      </div>,
    );
  }
  if (ext.legal_validation_url) {
    blocks.push(<SignLink key="legal" url={ext.legal_validation_url} title="法人验证" note="请法人使用微信扫码，或打开链接完成身份验证。" />);
  }
  if (!blocks.length) return null;
  return <div className="gp-af-view">{blocks}</div>;
}

/** 签约 / 授权 / 验证链接：链接 + 复制 + 二维码。 */
export function SignLink({ url, title = '签约链接', note = '请商户使用对应 App 扫码，或打开链接完成签约 / 授权。' }: { url: string; title?: string; note?: string }) {
  return (
    <div className="gp-af-sign">
      <QRCode value={url} size={132} label={`${title}二维码`} />
      <div className="gp-af-sign-main">
        <strong>{title}</strong>
        <span className="gp-af-muted">{note}</span>
        <span className="gp-af-sign-url">
          <a href={url} target="_blank" rel="noopener noreferrer">
            {url}
          </a>
          <CopyButton text={url} label={`复制${title}`} />
        </span>
      </div>
    </div>
  );
}

// ---------- 操作 ----------

async function run(fn: () => Promise<unknown>, success: string | ((r: unknown) => string)): Promise<boolean> {
  try {
    const r = await fn();
    toast.success(typeof success === 'function' ? success(r) : success);
    return true;
  } catch (err) {
    toast.error(errorMessage(err));
    return false;
  }
}

/** 确认后执行敏感操作：有 authorize 时由它收集密码，否则普通确认。取消或失败返回 false（失败已弹出提示）。 */
async function guarded(ask: ApplyConfirm, authorize: ApplyAuthorize | undefined, call: (extra: Record<string, unknown>) => Promise<unknown>, success: string | ((r: unknown) => string)): Promise<boolean> {
  if (!authorize) return (await confirm(ask)) && run(() => call({}), success);
  try {
    let res: unknown;
    const done = await authorize(ask, async (extra) => {
      res = await call(extra);
    });
    if (done) toast.success(typeof success === 'function' ? success(res) : success);
    return done;
  } catch (err) {
    toast.error(errorMessage(err));
    return false;
  }
}

function msgOf(r: unknown, fallback: string): string {
  const m = r && typeof r === 'object' ? (r as { msg?: unknown }).msg : undefined;
  return typeof m === 'string' && m ? m : fallback;
}

/** 进件申请的通用写操作（后台与商户端路径相同）。全部返回是否成功；失败已弹出提示。 */
export const applyActions = {
  /** 提交上游（草稿 / 已驳回）。 */
  async submit(api: ApiClient, a: Applyment, authorize?: ApplyAuthorize): Promise<boolean> {
    const fee = !a.paid && Number(a.price) > 0 ? `提交时将从余额扣除进件费 ¥${a.price}（驳回后重新提交不再收费）。` : '';
    return guarded(
      { title: '提交审核？', content: `${fee}提交后在审核结果出来前不能修改。`, confirmText: '提交' },
      authorize,
      (extra) => api.post(`/applyments/${a.id}/submit`, extra),
      '已提交，等待上游审核',
    );
  },
  /** 向上游查询进度。 */
  query(api: ApiClient, a: Applyment): Promise<boolean> {
    return run(
      () => api.post(`/applyments/${a.id}/query`),
      (r) => {
        const st = r && typeof r === 'object' ? ((r as { applyment?: Applyment }).applyment ?? (r as Applyment)) : undefined;
        return st && typeof st.status_text === 'string' ? `已更新，当前状态：${st.status_text}` : '已查询最新进度';
      },
    );
  },
  /** 开关支付（已完成且已关联子通道）。 */
  async payStatus(api: ApiClient, a: Applyment, enabled: boolean, authorize?: ApplyAuthorize): Promise<boolean> {
    return guarded(
      {
        title: enabled ? '开启支付？' : '关闭支付？',
        content: enabled ? '开启后该进件对应的子通道恢复收款。' : '关闭后该进件对应的子通道停止收款，已下的订单不受影响。',
        tone: enabled ? 'primary' : 'danger',
        confirmText: enabled ? '开启' : '关闭',
      },
      authorize,
      (extra) => api.post(`/applyments/${a.id}/pay-status`, { ...extra, enabled }),
      enabled ? '已开启支付' : '已关闭支付',
    );
  },
  /** 删除。 */
  async remove(api: ApiClient, a: Applyment): Promise<boolean> {
    const ok = await confirm({ title: `删除进件申请 ${a.apply_no}？`, content: '删除后不可恢复，已上传的材料也会一并删除。', tone: 'danger', confirmText: '删除' });
    if (!ok) return false;
    return run(() => api.delete(`/applyments/${a.id}`), '已删除');
  },
  /** 执行插件操作按钮（type = action）。`url` 是本次新生成的签约 / 授权链接，只返回这一次，需要当场展示。 */
  async op(api: ApiClient, a: Applyment, op: ApplyOperation, authorize?: ApplyAuthorize): Promise<{ ok: boolean; url?: string }> {
    let url: string | undefined;
    const call = async (extra: Record<string, unknown>) => {
      const r = await api.post<{ url?: string } | null>(`/applyments/${a.id}/op`, { ...extra, op: op.key });
      url = r?.url || undefined;
      return r;
    };
    const success = (r: unknown) => msgOf(r, `已执行：${op.label}`);
    const ok = op.confirm || authorize ? await guarded({ title: `${op.label}？`, content: op.confirm ?? '', confirmText: op.label }, authorize, call, success) : await run(() => call({}), success);
    return { ok, url };
  },
};

/** 插件给出的操作按钮（link 打开新窗口；action 调接口后回调 onDone，返回了新链接时弹窗展示）。 */
export function ApplyOperations({ a, operations, onDone, authorize, size = 'md' }: { a: Applyment; operations: ApplyOperation[] | null | undefined; onDone: () => void; authorize?: ApplyAuthorize; size?: 'sm' | 'md' }) {
  const api = useApi();
  const [busy, setBusy] = useState<string | null>(null);
  const [link, setLink] = useState<string | null>(null);
  return (
    <>
      <Modal open={link !== null} onClose={() => setLink(null)} title="签约 / 授权链接" footer={<Button onClick={() => setLink(null)}>关闭</Button>}>
        {link && <SignLink url={link} title="签约 / 授权链接" note="请用对应 App 扫码，或打开链接完成。链接有有效期且只能使用一次，请勿转发给他人。" />}
      </Modal>
      {(operations ?? []).map((op) =>
        op.type === 'link' ? (
          op.url ? (
            <ButtonAnchor key={op.key} size={size} icon="external" href={op.url} target="_blank" rel="noopener noreferrer">
              {op.label}
            </ButtonAnchor>
          ) : null
        ) : (
          <Button
            key={op.key}
            size={size}
            loading={busy === op.key}
            disabled={busy !== null}
            onClick={() => {
              setBusy(op.key);
              void applyActions.op(api, a, op, authorize).then(({ ok, url }) => {
                setBusy(null);
                if (url) setLink(url);
                if (ok) onDone();
              });
            }}
          >
            {op.label}
          </Button>
        ),
      )}
    </>
  );
}
