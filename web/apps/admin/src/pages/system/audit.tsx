import { Button, Descriptions, Modal, formatTime, statusLabel } from '@goepay/ui';
import { useState } from 'react';
import type { AuditLog } from '../../lib/types';

/** 审计动作的中文名（docs/CONSOLE_API_ADMIN.md 第 19 节；扩展模块的动作未收录时直接显示动作名）。 */
export const ACTION_TEXT: Record<string, string> = {
  login: '登录',
  login_fail: '登录失败',
  logout: '退出登录',
  'password.change': '修改密码',
  'admin.totp.enable': '开启二次验证',
  'admin.totp.disable': '关闭二次验证',
  'admin.session.revoke': '下线会话',
  'admin.reauth.fail': '高危操作密码确认失败',
  'order.refund': '订单退款',
  'order.sync': '补单',
  'order.renotify': '重发通知',
  'order.freeze': '冻结订单',
  'order.unfreeze': '解冻订单',
  'order.close': '关闭订单',
  'order.channel': '更换订单通道',
  'order.export': '导出订单',
  'refund.sync': '查询退款',
  'refund.resolve': '人工处理退款',
  'notify.resend_failed': '批量重发通知',
  'merchant.create': '新增商户',
  'merchant.update': '编辑商户',
  'merchant.password.admin_reset': '重置商户密码',
  'merchant.key.admin_reset': '重置商户密钥',
  'merchant.public_key.admin_update': '设置商户公钥',
  'merchant.balance.adjust': '调整商户余额',
  'merchant.unlock': '解除商户锁定',
  'merchant.kick': '商户强制下线',
  'merchant.totp.admin_reset': '清除商户二次验证',
  'merchant.impersonate': '模拟登录商户',
  'applyment.authorized': '进件授权完成',
  'applyment.authorize_rejected': '拒绝进件授权',
  'merchant.password.rehash_legacy': '包装旧版商户密码哈希',
  'group.create': '新增商户组',
  'group.update': '编辑商户组',
  'group.delete': '删除商户组',
  'group.rules.update': '修改支付规则',
  'domain.review': '审核域名',
  'domain.admin_add': '添加域名',
  'domain.admin_delete': '删除域名',
  'invite.create': '生成邀请码',
  'invite.delete': '删除邀请码',
  'balance.export': '导出资金明细',
  'channel.create': '新增通道',
  'channel.update': '编辑通道',
  'channel.status': '开关通道',
  'channel.copy': '复制通道',
  'channel.delete': '删除通道',
  'channel.test': '测试通道',
  'pay_type.save': '保存支付方式',
  'pay_type.delete': '删除支付方式',
  'roll.save': '保存轮询组',
  'roll.delete': '删除轮询组',
  'wx_account.save': '保存公众号/小程序',
  'wx_account.delete': '删除公众号/小程序',
  'settle.create': '生成结算单',
  'settle.auto_run': '执行自动结算',
  'settle.complete': '结算完成',
  'settle.reject': '驳回结算',
  'settle.pay': '结算打款',
  'settle.export': '导出结算',
  'settle.batch.create': '生成结算批次',
  'settle.batch.complete': '批次完成',
  'settle.batch.export': '导出批次',
  'transfer.create': '发起代付',
  'transfer.sync': '查询代付',
  'transfer.fail': '作废代付',
  'complaint.reply': '回复投诉',
  'complaint.complete': '完结投诉',
  'complaint.sync': '同步投诉',
  'blacklist.add': '添加黑名单',
  'blacklist.remove': '移除黑名单',
  'system.config.update': '修改系统设置',
  'system.config.clear': '恢复默认设置',
  'system.platform_key.regenerate': '重新生成平台密钥',
  'announcement.save': '保存公告',
  'announcement.delete': '删除公告',
  'job.update': '修改定时任务',
  'job.run': '运行定时任务',
  'stats.recalc': '重算统计',
  'admin.create': '新增管理员',
  'admin.update': '编辑管理员',
  'admin.delete': '删除管理员',
  'admin.password.reset': '重置管理员密码',
  'admin.kick': '管理员强制下线',
  'admin.totp.reset': '清除管理员二次验证',
};

export function actionText(action: string): string {
  return ACTION_TEXT[action] ?? action;
}

/** 操作人：`管理员 admin` / `商户 1008` / `系统`。 */
export function actorText(r: AuditLog): string {
  const type = r.actor_type_name || statusLabel('actor', r.actor_type);
  if (r.actor_type === 0) return type;
  return `${type} ${r.actor_name || r.actor_id}`;
}

/** detail 的一行摘要（键=值）。 */
export function detailSummary(d: Record<string, unknown> | null | undefined): string {
  if (!d) return '';
  return Object.entries(d)
    .map(([k, v]) => `${k}=${typeof v === 'object' && v !== null ? JSON.stringify(v) : String(v)}`)
    .join(' · ');
}

const T = { view: '详情', title: '日志详情', time: '时间', actor: '操作人', action: '动作', target: '操作对象', ip: 'IP', detail: '详细内容', none: '无', close: '关闭' };

/** 审计日志的「详情」按钮 + 弹窗（detail JSON 格式化展示）。 */
export function AuditDetailButton({ log }: { log: AuditLog }) {
  const [open, setOpen] = useState(false);
  const hasDetail = log.detail && Object.keys(log.detail).length > 0;
  return (
    <>
      <Button size="sm" variant="text" onClick={() => setOpen(true)}>
        {T.view}
      </Button>
      <Modal open={open} onClose={() => setOpen(false)} title={T.title} width={600} footer={<Button onClick={() => setOpen(false)}>{T.close}</Button>}>
        <Descriptions
          items={[
            { label: T.time, value: formatTime(log.created_at) },
            { label: T.actor, value: actorText(log) },
            { label: T.action, value: `${actionText(log.action)}（${log.action}）` },
            { label: T.target, value: log.target || '-', mono: true },
            { label: T.ip, value: log.ip || '-', mono: true },
          ]}
        />
        <div className="ad-form-section" style={{ gap: 6 }}>
          <span className="pa-label">{T.detail}</span>
          {hasDetail ? <pre className="gp-code sys-json">{JSON.stringify(log.detail, null, 2)}</pre> : <p className="ad-hint">{T.none}</p>}
        </div>
      </Modal>
    </>
  );
}
