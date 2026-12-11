import {
  Alert,
  Button,
  Card,
  CopyButton,
  Copyable,
  Descriptions,
  FormField,
  Modal,
  PayMethod,
  RadioGroup,
  StatusBadge,
  Switch,
  Table,
  Tag,
  TextLink,
  Textarea,
  formatMoney,
  statusLabel,
  toast,
  useApi,
  useSession,
  type Column,
} from '@goepay/ui';
import { useQueryClient } from '@tanstack/react-query';
import { useState } from 'react';
import { Async } from '../../components/Async';
import { SensitiveDialog } from '../../components/SensitiveDialog';
import { docsUrl, rateRange } from '../../lib/format';
import { useGet } from '../../lib/query';
import type { DeveloperInfo, DeveloperPayType, DeveloperPayTypes } from '../../types';

const T = {
  basic: '接入信息',
  basicSub: '对接支付接口时用到的商户身份与网关地址',
  pid: '商户 ID',
  apiUrl: '接口地址',
  docs: '开发文档',
  keys: '签名密钥',
  keysSub: '密钥等同于账户凭证，请妥善保管，不要发给他人或提交到代码仓库',
  md5: '商户密钥（MD5）',
  md5Desc: '用于 MD5 签名，以及「商户 ID + 密钥」登录',
  md5Disabled: '当前签名方式为「仅 RSA」，MD5 密钥不能用于接口签名',
  reveal: '查看',
  reset: '重置',
  revealTitle: '查看商户密钥',
  revealNote: '每次查看都会记入操作日志。',
  keyShown: '商户密钥',
  keyShownNote: '关闭窗口后密钥不会保留在页面上。',
  newKey: '新的商户密钥',
  newKeyNote: '旧密钥已经失效，请尽快更新到你的业务系统。其它设备上的登录已下线。',
  copyKey: '复制密钥',
  close: '关闭',
  resetTitle: '重置商户密钥',
  resetWarn: '重置后旧密钥立即失效：使用旧密钥签名的接口请求会全部失败，直到业务系统换上新密钥。其它设备上的登录也会下线。',
  resetConfirm: '确认重置',
  keyType: '签名方式',
  keyTypeDesc: '「仅 RSA」更安全：接口请求必须用商户 RSA 私钥签名，MD5 密钥不再被接受',
  change: '修改',
  keyTypeTitle: '修改签名方式',
  keyTypeNeedPub: '切换到「仅 RSA」前需要先配置商户 RSA 公钥。',
  keyTypeSaved: '签名方式已更新',
  pub: '商户 RSA 公钥',
  pubDesc: '你自己生成的 RSA 密钥对中的公钥（不低于 2048 位），平台用它验证接口请求的签名',
  pubSet: '已配置',
  pubUnset: '未配置',
  pubEdit: '配置',
  pubView: '查看 / 更换',
  pubTitle: '配置商户 RSA 公钥',
  pubLabel: '公钥内容',
  pubPlaceholder: '粘贴 PEM（-----BEGIN PUBLIC KEY----- …）或 base64 文本；留空并提交表示清除',
  pubCurrent: '当前公钥',
  pubSaved: '公钥已保存',
  pubCleared: '公钥已清除',
  pubClearBlocked: '签名方式为「仅 RSA」时不能清除公钥',
  save: '保存',
  platform: '平台公钥',
  platformDesc: '用它验证平台异步通知与接口响应里的 RSA 签名',
  view: '查看',
  platformTitle: '平台 RSA 公钥',
  pem: 'PEM 格式',
  base64: 'Base64（单行）',
  copy: '复制',
  keyLogin: '密钥登录',
  keyLoginDesc: '允许用「商户 ID + 商户密钥」登录商户中心。不需要时建议关闭',
  keyLoginOnTitle: '开启密钥登录',
  keyLoginOffTitle: '关闭密钥登录',
  keyLoginOn: '开启后，任何持有商户密钥的人都可以登录商户中心。',
  keyLoginOff: '关闭后只能用账号密码登录。',
  keyLoginSaved: (on: boolean) => (on ? '密钥登录已开启' : '密钥登录已关闭'),
  on: '已开启',
  off: '已关闭',
  rates: '支付方式与费率',
  ratesSub: '数值仅供参考，实际以下单时选中的通道为准',
  feeMode: '手续费承担方',
  payLimit: '单笔限额',
  followSystem: '跟随系统设置',
  limitRange: (a: string, b: string) => `${a} – ${b}`,
  refund: '退款功能',
  transfer: '代付功能',
  enabled: '已开通',
  disabled: '未开通',
  colMethod: '支付方式',
  colCode: '调用值',
  colShare: '商户分成',
  colFee: '手续费率',
  colAvail: '状态',
  available: '可用',
  unavailable: '暂无通道',
  ratesEmpty: '暂无可用的支付方式',
  ratesCaption: '支付方式与费率',
};

type Dialog = null | 'reveal' | 'reset' | 'keyType' | 'pub' | 'platform' | 'keyLogin';

/** API 接入 · 密钥信息：接入参数、密钥查看/重置、签名方式、RSA 公钥、密钥登录、费率。 */
export default function Keys() {
  const q = useGet<DeveloperInfo>('/developer/info');
  return <Async query={q}>{(info) => <View info={info} />}</Async>;
}

function View({ info }: { info: DeveloperInfo }) {
  const api = useApi();
  const qc = useQueryClient();
  const { refresh } = useSession();
  const [dialog, setDialog] = useState<Dialog>(null);
  // 明文密钥只放在组件状态里，关闭展示窗口即清除；不写入任何本地存储
  const [shownKey, setShownKey] = useState<{ key: string; fresh: boolean } | null>(null);
  const [keyType, setKeyType] = useState(info.key_type);
  const [pub, setPub] = useState('');
  const close = () => setDialog(null);
  const patch = (p: Partial<DeveloperInfo>) => qc.setQueryData<DeveloperInfo>([api.base, '/developer/info', null], (cur) => (cur ? { ...cur, ...p } : cur));
  const docUrl = docsUrl(info.api_url);

  return (
    <>
      <div className="mc-grid-2">
        <Card title={T.basic} sub={T.basicSub}>
          <Descriptions
            items={[
              { label: T.pid, value: <Copyable text={String(info.merchant_id)} mono /> },
              { label: T.apiUrl, value: <Copyable text={info.api_url} mono /> },
              { label: T.feeMode, value: statusLabel('feeMode', info.fee_mode) },
              { label: T.payLimit, value: info.pay_min == null && info.pay_max == null ? T.followSystem : T.limitRange(info.pay_min == null ? '-' : formatMoney(info.pay_min), info.pay_max == null ? '-' : formatMoney(info.pay_max)) },
              { label: T.refund, value: <Tag tone={info.refund_enabled ? 'success' : 'neutral'}>{info.refund_enabled ? T.enabled : T.disabled}</Tag> },
              { label: T.transfer, value: <Tag tone={info.transfer_enabled ? 'success' : 'neutral'}>{info.transfer_enabled ? T.enabled : T.disabled}</Tag> },
              {
                label: T.docs,
                value: (
                  <span className="gp-copy">
                    <TextLink to="/developer/docs">{T.docs}</TextLink>
                    <a className="pa-link" href={docUrl} target="_blank" rel="noopener noreferrer">
                      {docUrl}
                    </a>
                  </span>
                ),
              },
            ]}
          />
        </Card>

        <Card title={T.keys} sub={T.keysSub}>
          <div className="mc-kv">
            <div className="mc-kv-row">
              <div className="mc-kv-text">
                <span className="mc-kv-title">{T.md5}</span>
                <span className="mc-kv-desc">
                  <code className="pa-mono">{info.api_key_masked || '-'}</code>
                </span>
                <span className="mc-kv-desc">{info.key_type === 1 ? T.md5Disabled : T.md5Desc}</span>
              </div>
              <div className="mc-kv-actions">
                <Button size="sm" icon="eye" onClick={() => setDialog('reveal')}>
                  {T.reveal}
                </Button>
                <Button size="sm" variant="danger" icon="refresh" onClick={() => setDialog('reset')}>
                  {T.reset}
                </Button>
              </div>
            </div>

            <div className="mc-kv-row">
              <div className="mc-kv-text">
                <span className="mc-kv-title">
                  {T.keyType}
                  <StatusBadge kind="keyType" value={info.key_type} plain />
                </span>
                <span className="mc-kv-desc">{T.keyTypeDesc}</span>
              </div>
              <div className="mc-kv-actions">
                <Button
                  size="sm"
                  icon="edit"
                  onClick={() => {
                    setKeyType(info.key_type);
                    setDialog('keyType');
                  }}
                >
                  {T.change}
                </Button>
              </div>
            </div>

            <div className="mc-kv-row">
              <div className="mc-kv-text">
                <span className="mc-kv-title">
                  {T.pub}
                  <Tag tone={info.has_public_key ? 'success' : 'neutral'}>{info.has_public_key ? T.pubSet : T.pubUnset}</Tag>
                </span>
                <span className="mc-kv-desc">{T.pubDesc}</span>
              </div>
              <div className="mc-kv-actions">
                <Button
                  size="sm"
                  icon="key"
                  onClick={() => {
                    setPub('');
                    setDialog('pub');
                  }}
                >
                  {info.has_public_key ? T.pubView : T.pubEdit}
                </Button>
              </div>
            </div>

            <div className="mc-kv-row">
              <div className="mc-kv-text">
                <span className="mc-kv-title">{T.platform}</span>
                <span className="mc-kv-desc">{T.platformDesc}</span>
              </div>
              <div className="mc-kv-actions">
                <Button size="sm" icon="eye" onClick={() => setDialog('platform')}>
                  {T.view}
                </Button>
                <CopyButton text={info.platform_public_key_pem} label={`${T.copy}${T.platform}`} />
              </div>
            </div>

            {info.key_login_open && (
              <div className="mc-kv-row">
                <div className="mc-kv-text">
                  <span className="mc-kv-title">
                    {T.keyLogin}
                    <Tag tone={info.key_login ? 'warning' : 'neutral'}>{info.key_login ? T.on : T.off}</Tag>
                  </span>
                  <span className="mc-kv-desc">{T.keyLoginDesc}</span>
                </div>
                <div className="mc-kv-actions">
                  <Switch aria-label={T.keyLogin} checked={info.key_login} onCheckedChange={() => setDialog('keyLogin')} />
                </div>
              </div>
            )}
          </div>
        </Card>
      </div>

      <PayTypes />

      {/* 查看密钥 */}
      <SensitiveDialog
        open={dialog === 'reveal'}
        onClose={close}
        title={T.revealTitle}
        confirmText={T.reveal}
        onSubmit={async (password) => {
          const res = await api.post<{ api_key: string }>('/developer/key/reveal', { password });
          close();
          setShownKey({ key: res.api_key, fresh: false });
        }}
      >
        <p>{T.revealNote}</p>
      </SensitiveDialog>

      {/* 重置密钥 */}
      <SensitiveDialog
        open={dialog === 'reset'}
        onClose={close}
        title={T.resetTitle}
        confirmText={T.resetConfirm}
        tone="danger"
        onSubmit={async (password) => {
          const res = await api.post<{ api_key: string }>('/developer/key/reset', { password });
          close();
          setShownKey({ key: res.api_key, fresh: true });
          void qc.invalidateQueries({ queryKey: [api.base, '/developer/info'] });
        }}
      >
        <Alert tone="danger">{T.resetWarn}</Alert>
      </SensitiveDialog>

      <Modal open={shownKey !== null} onClose={() => setShownKey(null)} title={shownKey?.fresh ? T.newKey : T.keyShown} closeOnScrim={false} footer={<Button onClick={() => setShownKey(null)}>{T.close}</Button>}>
        {shownKey && (
          <div className="mc-form">
            <div className="mc-secret">
              <code>{shownKey.key}</code>
              <CopyButton text={shownKey.key} label={T.copyKey} />
            </div>
            <Alert tone={shownKey.fresh ? 'warning' : 'info'}>{shownKey.fresh ? T.newKeyNote : T.keyShownNote}</Alert>
          </div>
        )}
      </Modal>

      {/* 签名方式 */}
      <SensitiveDialog
        open={dialog === 'keyType'}
        onClose={close}
        title={T.keyTypeTitle}
        confirmText={T.save}
        onSubmit={async (password) => {
          const res = await api.put<{ key_type: number }>('/developer/key-type', { key_type: keyType, password });
          patch({ key_type: res.key_type });
          toast.success(T.keyTypeSaved);
          close();
        }}
      >
        <FormField label={T.keyType}>
          <RadioGroup<number>
            aria-label={T.keyType}
            value={keyType}
            onChange={setKeyType}
            options={[
              { value: 0, label: statusLabel('keyType', 0) },
              { value: 1, label: statusLabel('keyType', 1) },
            ]}
          />
        </FormField>
        {keyType === 1 && !info.has_public_key && <Alert tone="warning">{T.keyTypeNeedPub}</Alert>}
      </SensitiveDialog>

      {/* 商户公钥 */}
      <SensitiveDialog
        open={dialog === 'pub'}
        onClose={close}
        title={T.pubTitle}
        confirmText={T.save}
        width={560}
        onSubmit={async (password) => {
          const res = await api.put<{ public_key: string; has_public_key: boolean }>('/developer/public-key', { public_key: pub.trim(), password });
          patch({ public_key: res.public_key, has_public_key: res.has_public_key });
          toast.success(res.has_public_key ? T.pubSaved : T.pubCleared);
          close();
        }}
      >
        {info.has_public_key && (
          <FormField label={T.pubCurrent}>
            <pre className="gp-code mc-pre" tabIndex={0}>
              {info.public_key}
            </pre>
          </FormField>
        )}
        <FormField label={T.pubLabel} help={info.key_type === 1 ? T.pubClearBlocked : undefined}>
          <Textarea mono rows={6} spellCheck={false} autoComplete="off" placeholder={T.pubPlaceholder} value={pub} onValueChange={setPub} data-autofocus />
        </FormField>
      </SensitiveDialog>

      {/* 平台公钥 */}
      <Modal open={dialog === 'platform'} onClose={close} title={T.platformTitle} width={600} footer={<Button onClick={close}>{T.close}</Button>}>
        <div className="mc-form">
          <FormField label={T.pem}>
            <pre className="gp-code mc-pre" tabIndex={0}>
              {info.platform_public_key_pem}
            </pre>
          </FormField>
          <div className="mc-form-actions">
            <Copyable text={info.platform_public_key_pem} label={`${T.copy} ${T.pem}`}>
              {T.pem}
            </Copyable>
            <Copyable text={info.platform_public_key} label={`${T.copy} ${T.base64}`}>
              {T.base64}
            </Copyable>
          </div>
        </div>
      </Modal>

      {/* 密钥登录 */}
      <SensitiveDialog
        open={dialog === 'keyLogin'}
        onClose={close}
        title={info.key_login ? T.keyLoginOffTitle : T.keyLoginOnTitle}
        tone={info.key_login ? 'primary' : 'danger'}
        onSubmit={async (password) => {
          const res = await api.put<{ key_login: boolean }>('/developer/key-login', { enabled: !info.key_login, password });
          patch({ key_login: res.key_login });
          void refresh();
          toast.success(T.keyLoginSaved(res.key_login));
          close();
        }}
      >
        <p>{info.key_login ? T.keyLoginOff : T.keyLoginOn}</p>
      </SensitiveDialog>
    </>
  );
}

function PayTypes() {
  const q = useGet<DeveloperPayTypes>('/developer/pay-types');
  const columns: Column<DeveloperPayType>[] = [
    { key: 'show_name', title: T.colMethod, render: (r) => <PayMethod name={r.name} showName={r.show_name} /> },
    { key: 'name', title: T.colCode, mono: true },
    { key: 'rate', title: T.colShare, align: 'right', render: (r) => (r.available ? rateRange(r.rate_min, r.rate_max) : '-') },
    { key: 'fee', title: T.colFee, align: 'right', render: (r) => (r.available ? rateRange(r.fee_rate_min, r.fee_rate_max) : '-') },
    { key: 'available', title: T.colAvail, render: (r) => <Tag tone={r.available ? 'success' : 'neutral'}>{r.available ? T.available : T.unavailable}</Tag> },
  ];
  return (
    <Card title={T.rates} sub={T.ratesSub}>
      <Table caption={T.ratesCaption} columns={columns} rows={q.data?.items} rowKey="pay_type_id" loading={q.isPending} error={q.isError ? q.error : null} onRetry={() => void q.refetch()} empty={T.ratesEmpty} skeletonRows={3} />
    </Card>
  );
}
