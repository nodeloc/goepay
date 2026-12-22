import { confirm, errorMessage, formatMoney, toast, useApi } from '@goepay/ui';
import { showSecret } from '../../components/Bits';
import { formDialog, type DialogField } from '../../components/FormDialog';
import { newBizNo } from '../../lib/bizno';
import { useInvalidate } from '../../lib/query';
import type { BalanceRecord, Merchant } from '../../lib/types';

/** 商户敏感操作的文案。 */
export const OT = {
  balance: '调整余额',
  balanceDir: '调整方向',
  balanceAdd: '增加',
  balanceSub: '扣减',
  amount: '金额',
  remark: '调整原因',
  remarkHelp: '必填，会写入资金流水（自动附上操作人）',
  allowNegative: '允许扣成负数',
  allowNegativeHelp: '仅扣减时有效；默认余额不足时拒绝',
  balanceDone: (b: string) => `余额已调整，当前余额 ${formatMoney(b)}`,
  balanceDup: (b: string) => `该调整已处理过（重复提交），未再次变动余额；当时调整后余额 ${formatMoney(b)}`,
  resetPwd: '重置登录密码',
  resetPwdDesc: '重置后该商户的全部登录会话会被下线，并解除登录锁定。',
  newPwd: '新密码',
  newPwdHelp: '留空则生成 14 位随机密码（仅显示一次）',
  resetPwdDone: '登录密码已重置',
  genPwdTitle: '新的登录密码',
  resetKey: '重置 API 密钥',
  resetKeyContent: '旧密钥会立即失效，商户的接口请求在更换密钥前都会验签失败。确定重置？',
  newKeyTitle: '新的 API 密钥',
  revokeFailed: '密钥已更换，但下线商户旧会话失败，请再执行一次「强制下线」',
  apiKey: 'API 密钥（key）',
  publicKey: '商户 RSA 公钥',
  publicKeyDesc: 'PEM 或 Base64 格式，至少 2048 位；留空保存表示清除（签名方式为「仅 RSA」时不能清除）。',
  publicKeyDone: '公钥已保存',
  publicKeyCleared: '公钥已清除',
  unlock: '解除登录锁定',
  unlockContent: '清除该商户的登录失败计数与锁定状态？',
  unlockDone: '已解除登录锁定',
  kick: '强制下线',
  kickContent: '吊销该商户的全部登录会话，商户需要重新登录。',
  kickDone: (n: number) => `已下线 ${n} 个会话`,
  resetTotp: '清除二次验证',
  resetTotpContent: '清除后商户登录不再需要动态验证码，且全部会话会被下线。仅在商户丢失验证器时使用。',
  resetTotpDone: '已清除二次验证',
  impersonate: '登录商户后台',
  impersonateDesc: '以该商户身份登录商户中心（新窗口打开）。操作会在管理员与商户两侧写入审计日志；会话 30 分钟无操作或满 1 小时自动退出。',
  myPassword: '你的登录密码',
  myPasswordHelp: '商户安全设置属于高危操作，需要再次输入你本人的后台登录密码',
  impersonateDone: '已登录商户后台',
  approve: '审核通过',
  approveContent: '审核通过后商户状态变为「正常」，可以登录与收款。',
  approveDone: '已审核通过',
  ban: '封禁商户',
  banContent: '封禁后商户无法登录与收款，全部会话立即下线。',
  banDone: '商户已封禁',
  unban: '解除封禁',
  unbanContent: '恢复为正常状态？',
  unbanDone: '已解除封禁',
  payOn: '开启收款',
  payOff: '关闭收款',
  payOffContent: '关闭后该商户的全部下单请求将被拒绝。',
  payDone: (on: boolean) => (on ? '已开启收款' : '已关闭收款'),
  confirm: '确定',
};

type M = Pick<Merchant, 'id' | 'status' | 'pay_status' | 'public_key' | 'name'>;

/** 商户安全设置（merchant.security）类操作都要再次输入本人的登录密码。 */
export const adminPasswordField: DialogField = {
  name: 'admin_password',
  label: OT.myPassword,
  type: 'password',
  required: true,
  autoComplete: 'current-password',
  help: OT.myPasswordHelp,
};

/**
 * 商户敏感操作（列表页与详情页共用）。每个函数返回 true 表示已执行成功。
 * 二次确认、原因填写、一次性明文展示都在这里处理；完成后刷新商户相关查询。
 */
export function useMerchantOps() {
  const api = useApi();
  const invalidate = useInvalidate();
  const refresh = () => invalidate('/merchants', '/balance-records', '/badges', '/dashboard');
  const fail = (err: unknown) => {
    toast.error(errorMessage(err));
    return false;
  };
  const simple = async (m: M, opts: { title: string; content: string; danger?: boolean; path: string; done: string | ((r: unknown) => string); method?: 'post' | 'put'; body?: unknown }) => {
    if (!(await confirm({ title: `${opts.title}（商户 ${m.id}）`, content: opts.content, tone: opts.danger ? 'danger' : 'primary', confirmText: opts.title }))) return false;
    try {
      const r = opts.method === 'put' ? await api.put(opts.path, opts.body) : await api.post(opts.path, opts.body);
      toast.success(typeof opts.done === 'function' ? opts.done(r) : opts.done);
      refresh();
      return true;
    } catch (err) {
      return fail(err);
    }
  };

  return {
    adjustBalance: async (m: M) => {
      // 打开弹窗时生成幂等键，弹窗内重试复用同一个：超时后再点提交不会重复调账
      const requestId = newBizNo('ADJ');
      const r = await formDialog<{ record: BalanceRecord; balance: string; duplicate?: boolean }>({
        title: `${OT.balance}（商户 ${m.id}）`,
        tone: 'danger',
        submitText: OT.balance,
        fields: [
          { name: 'direction', label: OT.balanceDir, type: 'radio', value: '1', options: [{ value: '1', label: OT.balanceAdd }, { value: '2', label: OT.balanceSub }] },
          { name: 'amount', label: OT.amount, type: 'money', required: true, validate: (v) => (v === '0' || v === '0.0' || v === '0.00' ? '金额须大于 0' : undefined) },
          { name: 'remark', label: OT.remark, type: 'textarea', required: true, maxLength: 200, help: OT.remarkHelp },
          { name: 'allow_negative', label: OT.allowNegative, type: 'checkbox', help: OT.allowNegativeHelp, visible: (v) => v.direction === '2' },
        ],
        onSubmit: (v) =>
          api.post<{ record: BalanceRecord; balance: string; duplicate?: boolean }>(`/merchants/${m.id}/balance`, {
            request_id: requestId,
            direction: Number(v.direction),
            amount: v.amount,
            remark: v.remark,
            allow_negative: v.direction === '2' && v.allow_negative === true,
          }),
      });
      if (!r) return false;
      if (r.duplicate) toast.info(OT.balanceDup(r.balance));
      else toast.success(OT.balanceDone(r.balance));
      refresh();
      return true;
    },

    resetPassword: async (m: M) => {
      const r = await formDialog<{ generated: boolean; password?: string }>({
        title: `${OT.resetPwd}（商户 ${m.id}）`,
        description: OT.resetPwdDesc,
        tone: 'danger',
        submitText: OT.resetPwd,
        fields: [{ name: 'password', label: OT.newPwd, type: 'password', autoComplete: 'new-password', help: OT.newPwdHelp, maxLength: 128 }, adminPasswordField],
        onSubmit: (v) =>
          api.post<{ generated: boolean; password?: string }>(`/merchants/${m.id}/reset-password`, {
            ...(v.password ? { password: v.password } : {}),
            admin_password: v.admin_password,
          }),
      });
      if (!r) return false;
      refresh();
      if (r.generated && r.password) await showSecret({ title: OT.genPwdTitle, items: [{ label: OT.newPwd, value: r.password }] });
      else toast.success(OT.resetPwdDone);
      return true;
    },

    resetKey: async (m: M) => {
      const r = await formDialog<{ api_key: string; revoke_failed?: boolean }>({
        title: `${OT.resetKey}（商户 ${m.id}）`,
        description: OT.resetKeyContent,
        tone: 'danger',
        submitText: OT.resetKey,
        fields: [adminPasswordField],
        onSubmit: (v) =>
          api.post<{ api_key: string; revoke_failed?: boolean }>(`/merchants/${m.id}/reset-key`, { admin_password: v.admin_password }),
      });
      if (!r) return false;
      refresh();
      if (r.revoke_failed) toast.error(OT.revokeFailed);
      await showSecret({ title: OT.newKeyTitle, items: [{ label: OT.apiKey, value: r.api_key }] });
      return true;
    },

    setPublicKey: async (m: M) => {
      const r = await formDialog<{ public_key: string }>({
        title: `${OT.publicKey}（商户 ${m.id}）`,
        description: OT.publicKeyDesc,
        width: 560,
        fields: [{ name: 'public_key', label: OT.publicKey, type: 'textarea', mono: true, rows: 7, value: m.public_key ?? '' }, adminPasswordField],
        onSubmit: (v) => api.put<{ public_key: string }>(`/merchants/${m.id}/public-key`, { public_key: v.public_key, admin_password: v.admin_password }),
      });
      if (!r) return false;
      toast.success(r.public_key ? OT.publicKeyDone : OT.publicKeyCleared);
      refresh();
      return true;
    },

    resetTotp: async (m: M) => {
      const r = await formDialog({
        title: `${OT.resetTotp}（商户 ${m.id}）`,
        description: OT.resetTotpContent,
        tone: 'danger',
        submitText: OT.resetTotp,
        fields: [adminPasswordField],
        onSubmit: (v) => api.post(`/merchants/${m.id}/reset-totp`, { admin_password: v.admin_password }).then(() => true),
      });
      if (!r) return false;
      toast.success(OT.resetTotpDone);
      refresh();
      return true;
    },

    unlock: (m: M) => simple(m, { title: OT.unlock, content: OT.unlockContent, path: `/merchants/${m.id}/unlock`, done: OT.unlockDone }),
    kick: (m: M) => simple(m, { title: OT.kick, content: OT.kickContent, danger: true, path: `/merchants/${m.id}/kick`, done: (r) => OT.kickDone((r as { revoked?: number } | null)?.revoked ?? 0) }),
    approve: (m: M) => simple(m, { title: OT.approve, content: OT.approveContent, method: 'put', path: `/merchants/${m.id}`, body: { status: 1 }, done: OT.approveDone }),
    ban: (m: M) => simple(m, { title: OT.ban, content: OT.banContent, danger: true, method: 'put', path: `/merchants/${m.id}`, body: { status: 0 }, done: OT.banDone }),
    unban: (m: M) => simple(m, { title: OT.unban, content: OT.unbanContent, method: 'put', path: `/merchants/${m.id}`, body: { status: 1 }, done: OT.unbanDone }),
    setPay: (m: M, on: boolean) =>
      on
        ? simple(m, { title: OT.payOn, content: `${OT.payOn}？`, method: 'put', path: `/merchants/${m.id}`, body: { pay_status: 1 }, done: OT.payDone(true) })
        : simple(m, { title: OT.payOff, content: OT.payOffContent, danger: true, method: 'put', path: `/merchants/${m.id}`, body: { pay_status: 0 }, done: OT.payDone(false) }),

    impersonate: async (m: M) => {
      const r = await formDialog<{ redirect: string }>({
        title: `${OT.impersonate}（商户 ${m.id}）`,
        description: OT.impersonateDesc,
        submitText: OT.impersonate,
        fields: [{ name: 'password', label: OT.myPassword, type: 'password', required: true }],
        onSubmit: (v) => api.post<{ redirect: string }>(`/merchants/${m.id}/impersonate`, { password: v.password }),
      });
      if (!r) return false;
      const to = r.redirect && r.redirect.startsWith('/') && !r.redirect.startsWith('//') ? r.redirect : '/merchant/';
      toast.success(OT.impersonateDone);
      window.open(to, '_blank', 'noopener');
      return true;
    },
  };
}

export type MerchantOps = ReturnType<typeof useMerchantOps>;
