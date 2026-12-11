/** 权限点（与后端 internal/model/perm.go 一致）。超级管理员拥有全部权限点。 */
export const P = {
  dashboard: 'dashboard.view',
  orderView: 'order.view',
  orderOperate: 'order.operate',
  orderRefund: 'order.refund',
  merchantView: 'merchant.view',
  merchantEdit: 'merchant.edit',
  merchantBalance: 'merchant.balance',
  /** 商户安全设置（高危）：重置密码 / 密钥 / 二次验证、设置公钥、开关代付与密钥登录、改结算账户 */
  merchantSecurity: 'merchant.security',
  channelView: 'channel.view',
  channelEdit: 'channel.edit',
  settleView: 'settle.view',
  settleOperate: 'settle.operate',
  transferView: 'transfer.view',
  transferOperate: 'transfer.operate',
  complaintView: 'complaint.view',
  complaintOperate: 'complaint.operate',
  risk: 'risk.manage',
  systemConfig: 'system.config',
  systemAdmin: 'system.admin',
  systemLog: 'system.log',
  merchantExport: 'merchant.export',
  // 商户增值（文档第 21 节）
  innerTransferView: 'inner_transfer.view',
  depositView: 'deposit.view',
  depositOperate: 'deposit.operate',
  inviteView: 'invite.view',
  inviteEdit: 'invite.edit',
  realnameView: 'realname.view',
  realnameReview: 'realname.review',
  // 分账与子通道（第 22 节）
  subchannelView: 'subchannel.view',
  subchannelEdit: 'subchannel.edit',
  psView: 'profitshare.view',
  psManage: 'profitshare.manage',
  psOperate: 'profitshare.operate',
  // 账户与触达（第 23 节）
  messagingView: 'messaging.view',
  messagingEdit: 'messaging.edit',
  // 进件
  applymentView: 'applyment.view',
  applymentOperate: 'applyment.operate',
  // 财务总账（第 24 节）
  ledgerView: 'ledger.view',
} as const;

/** 只有超级管理员能用的接口（管理员管理、模拟登录、重新生成平台密钥）用这个标记，配合 `useIsSuper()`。 */
export const SUPER = '__super__';
