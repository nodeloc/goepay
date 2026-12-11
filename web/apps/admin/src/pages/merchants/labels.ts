/** 审计动作的中文名（商户日志里常见的；未知的原样显示）。 */
const ACTIONS: Record<string, string> = {
  login: '登录成功',
  login_fail: '登录失败',
  logout: '退出登录',
  'password.change': '修改密码',
  'merchant.create': '创建商户',
  'merchant.update': '修改资料',
  'merchant.password.admin_reset': '管理员重置密码',
  'merchant.key.admin_reset': '管理员重置密钥',
  'merchant.public_key.admin_update': '管理员设置公钥',
  'merchant.balance.adjust': '调整余额',
  'merchant.unlock': '解除登录锁定',
  'merchant.kick': '强制下线',
  'merchant.totp.admin_reset': '清除二次验证',
  'merchant.impersonate': '管理员登录商户后台',
};

export function actionLabel(action: string): string {
  return ACTIONS[action] ?? action;
}
