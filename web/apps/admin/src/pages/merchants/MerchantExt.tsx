import {
  Alert,
  Button,
  Card,
  Descriptions,
  IconButton,
  RowActions,
  Table,
  Tag,
  TextLink,
  TwoLine,
  confirm,
  errorMessage,
  formatDate,
  formatMoney,
  formatTime,
  moneyToNumber,
  toast,
  useApi,
  useSession,
  type Column,
  type MenuEntry,
} from '@goepay/ui';
import { useState } from 'react';
import type { Paged } from '@goepay/ui';
import type { Identity, MerchantGrowth, SubChannel } from '../../lib/ext-types';
import { GATE_KIND, REALNAME_TONE, SUB_TONE, gateReason } from '../../lib/ext';
import { P } from '../../lib/perms';
import { useGet, useInvalidate } from '../../lib/query';
import { SCT, SubChannelEditor, deleteSub, reviewSub, subRange, toggleSub } from '../channels/SubChannelEditor';
import { GT, depositOpDialog, depositRequiredDialog, exemptRealnameDialog, groupTermDialog, inviterDialog, revokeRealnameDialog } from '../growth/ops';

/**
 * 商户详情页的扩展信息：增值（用户组到期、保证金、实名、邀请、系统门禁）、第三方账号绑定、子通道。
 * 数据分别来自 `/merchants/{id}/growth`、`/merchants/{id}/identities`、`/sub-channels?merchant_id=`。
 */

const T = {
  growth: '增值与限制',
  term: '用户组到期',
  termNone: '不会到期',
  termForever: '永久',
  termAt: (s: string) => `${s} 到期`,
  deposit: '保证金',
  depositOff: '未开启',
  depositVal: (b: string, r: string) => `${b} / 应缴 ${r}`,
  depositCustom: '单独设置',
  shortfall: (s: string) => `欠缴 ${s}`,
  realname: '实名认证',
  rnVerified: '已实名',
  rnNone: '未实名',
  rnPending: '有待审核的申请',
  inviter: '邀请人',
  invitees: '邀请的商户',
  inviteesN: (n: number) => `${n} 个`,
  gates: '被系统限制的功能',
  gatesHelp: '系统按规则自动关闭的开关（如未实名、保证金欠缴、用户组到期），条件消除后自动恢复。',
  none: '无',
  ops: '增值操作',
  setRequired: GT.required,
  refund: `${GT.refund}保证金`,
  offset: GT.offset,
  penalty: `${GT.penalty}保证金`,
  depositRecords: '保证金流水',
  rebates: '返利明细',
  identities: '第三方账号',
  idEmpty: '没有绑定第三方账号',
  provider: { wechat: '微信', alipay: '支付宝', phone: '手机号（已验证）' } as Record<string, string>,
  unbind: '解绑',
  unbindTitle: (p: string) => `解除商户的${p}绑定？`,
  unbindContent: '解绑后商户不能再用该账号快捷登录，可在商户中心重新绑定。',
  unbound: '已解绑',
  subs: '子通道',
  subsSub: '商户自有的通道参数，叠加在平台通道上收款',
  subsAll: '全部子通道',
  subsEmpty: '没有子通道',
  addSub: '添加子通道',
  colName: '子通道',
  colChannel: '所属通道',
  colRange: '金额区间',
  colStatus: '状态',
  more: '子通道操作',
};

// ---------------------------------------------------------------- 增值与限制

export function GrowthCard({ mid }: { mid: number }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const q = useGet<MerchantGrowth>(`/merchants/${mid}/growth`);
  const g = q.data;
  if (!g) return null;
  const refresh = () => invalidate(`/merchants/${mid}`, '/deposits', '/invites', '/realname');
  const run = async (p: Promise<unknown>, msg: string) => {
    if (await p) {
      toast.success(msg);
      refresh();
    }
  };

  const term = g.group_term;
  const dep = g.deposit;
  const rn = g.realname;
  const pending = rn.latest && rn.latest.status === 0 ? rn.latest : null;
  const canDeposit = can(P.depositOperate);
  const canRealname = can(P.realnameReview);

  const ops: MenuEntry[] = [];
  if (can(P.merchantEdit)) ops.push({ key: 'term', label: GT.groupTerm, icon: 'calendar', onSelect: () => void run(groupTermDialog(api, mid, term), GT.done.groupTerm) });
  if (canDeposit && dep.open) {
    ops.push(
      { type: 'separator', key: 's1' },
      { key: 'req', label: T.setRequired, icon: 'edit', onSelect: () => void run(depositRequiredDialog(api, mid, dep), GT.done.required) },
      { key: 'refund', label: T.refund, icon: 'undo', disabled: moneyToNumber(dep.balance) <= 0, onSelect: () => void run(depositOpDialog(api, mid, 'refund', dep.balance), GT.done.refund) },
      { key: 'offset', label: T.offset, icon: 'wallet', disabled: moneyToNumber(dep.balance) <= 0, onSelect: () => void run(depositOpDialog(api, mid, 'offset', dep.balance), GT.done.offset) },
      { key: 'penalty', label: T.penalty, icon: 'minus', danger: true, disabled: moneyToNumber(dep.balance) <= 0, onSelect: () => void run(depositOpDialog(api, mid, 'penalty', dep.balance), GT.done.penalty) },
    );
  }
  if (can(P.inviteEdit)) ops.push({ type: 'separator', key: 's2' }, { key: 'inviter', label: GT.inviter, icon: 'user', onSelect: () => void run(inviterDialog(api, mid, g.inviter?.id ?? null), GT.done.inviter) });
  if (canRealname) {
    ops.push({ type: 'separator', key: 's3' });
    if (rn.verified) ops.push({ key: 'revoke', label: GT.revoke, icon: 'x-circle', danger: true, onSelect: () => void run(revokeRealnameDialog(api, mid), GT.done.revoke) });
    else ops.push({ key: 'exempt', label: GT.exempt, icon: 'shield', onSelect: () => void run(exemptRealnameDialog(api, mid), GT.done.exempt) });
  }
  // 去掉开头与连续的分隔线
  const menu = ops.filter((o, i) => !('type' in o && o.type === 'separator' && (i === 0 || ('type' in ops[i - 1] && ops[i - 1].type === 'separator'))));

  const rnValue = rn.verified ? (
    <span className="gp-copy">
      <Tag tone="success">{T.rnVerified}</Tag>
      {rn.current && can(P.realnameView) && <TextLink to={`/certifications/${rn.current.id}`}>{rn.current.kind_name}</TextLink>}
    </span>
  ) : pending ? (
    <span className="gp-copy">
      <Tag tone={REALNAME_TONE[0]}>{T.rnPending}</Tag>
      {can(P.realnameView) && <TextLink to={`/certifications/${pending.id}`}>#{pending.id}</TextLink>}
    </span>
  ) : (
    <Tag tone="neutral">{rn.latest ? rn.latest.status_name : T.rnNone}</Tag>
  );

  return (
    <Card title={T.growth} tools={menu.length > 0 ? <RowActions items={menu} label={T.ops} /> : undefined}>
      <Descriptions
        items={[
          {
            label: T.term,
            value: !term ? T.termNone : term.expire_at === null ? T.termForever : T.termAt(formatTime(term.expire_at)),
          },
          {
            label: T.deposit,
            value: !dep.open ? (
              T.depositOff
            ) : (
              <TwoLine
                top={
                  <span>
                    {T.depositVal(formatMoney(dep.balance), formatMoney(dep.required))}
                    {dep.custom && (
                      <Tag plain tone="info" style={{ marginLeft: 6 }}>
                        {T.depositCustom}
                      </Tag>
                    )}
                  </span>
                }
                bottom={
                  <>
                    {moneyToNumber(dep.shortfall) > 0 && <span style={{ color: 'var(--pa-warning)' }}>{T.shortfall(formatMoney(dep.shortfall))} · </span>}
                    {can(P.depositView) && <TextLink to={`/deposits?tab=records&merchant_id=${mid}`}>{T.depositRecords}</TextLink>}
                  </>
                }
              />
            ),
          },
          { label: T.realname, value: rnValue },
          {
            label: T.inviter,
            value: g.inviter ? (
              <TextLink to={`/merchants/${g.inviter.id}`}>{g.inviter.name ? `${g.inviter.name}（${g.inviter.id}）` : g.inviter.id}</TextLink>
            ) : (
              '-'
            ),
          },
          {
            label: T.invitees,
            value:
              g.invitee_count > 0 && can(P.inviteView) ? (
                <TextLink to={`/invites?inviter_id=${mid}`}>{T.inviteesN(g.invitee_count)}</TextLink>
              ) : (
                T.inviteesN(g.invitee_count)
              ),
          },
        ]}
      />
      <div className="ad-form-section" style={{ gap: 6, marginTop: 12 }}>
        <span className="ad-hint" title={T.gatesHelp}>
          {T.gates}
        </span>
        {g.gates.length === 0 ? (
          <span>{T.none}</span>
        ) : (
          g.gates.map((x) => (
            <Alert key={x.kind} tone="warning">
              <b>{GATE_KIND[x.kind] ?? x.kind}</b>：{gateReason(x.reason)}
              <span className="ad-hint" style={{ marginLeft: 6 }}>
                {formatTime(x.created_at)}
              </span>
            </Alert>
          ))
        )}
      </div>
    </Card>
  );
}

// ---------------------------------------------------------------- 第三方账号

export function IdentitiesCard({ mid }: { mid: number }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const q = useGet<{ items: Identity[] }>(`/merchants/${mid}/identities`);
  const items = q.data?.items ?? [];
  const unbind = async (it: Identity) => {
    const name = T.provider[it.provider] ?? it.provider;
    if (!(await confirm({ title: T.unbindTitle(name), content: T.unbindContent, tone: 'danger', confirmText: T.unbind }))) return;
    try {
      await api.delete(`/merchants/${mid}/identities/${it.provider}`);
      toast.success(T.unbound);
      invalidate(`/merchants/${mid}/identities`);
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };
  return (
    <Card title={T.identities}>
      {q.data && items.length === 0 ? (
        <span className="ad-hint">{T.idEmpty}</span>
      ) : (
        <Descriptions
          items={items.map((it) => ({
            label: T.provider[it.provider] ?? it.provider,
            value: (
              <span className="gp-copy">
                <TwoLine top={it.account || it.nickname || <span className="pa-mono">{it.app_id}</span>} bottom={formatDate(it.created_at)} />
                {it.provider !== 'phone' && can(P.merchantEdit) && <IconButton icon="x-circle" label={T.unbind} variant="ghost" size="sm" onClick={() => void unbind(it)} />}
              </span>
            ),
          }))}
        />
      )}
    </Card>
  );
}

// ---------------------------------------------------------------- 子通道

export function SubChannelsCard({ mid }: { mid: number }) {
  const api = useApi();
  const invalidate = useInvalidate();
  const { can } = useSession();
  const editable = can(P.subchannelEdit);
  const q = useGet<Paged<SubChannel>>('/sub-channels', { merchant_id: mid, page_size: 50 });
  const [editing, setEditing] = useState<SubChannel | null | 'new'>(null);
  const refresh = () => invalidate('/sub-channels');
  const rows = q.data?.items ?? [];

  const columns: Column<SubChannel>[] = [
    { key: 'n', title: T.colName, render: (s) => <TwoLine top={s.name} bottom={`#${s.id}`} /> },
    { key: 'c', title: T.colChannel, render: (s) => <TwoLine top={s.channel_name} bottom={`#${s.channel_id}`} /> },
    { key: 'r', title: T.colRange, render: (s) => subRange(s) },
    { key: 's', title: T.colStatus, render: (s) => <Tag tone={SUB_TONE[s.status] ?? 'neutral'}>{s.status_text}</Tag> },
  ];
  if (editable) {
    columns.push({
      key: 'a',
      title: '',
      align: 'right',
      render: (s) => {
        const items: MenuEntry[] = [
          { key: 'edit', label: SCT.edit, icon: 'edit', onSelect: () => setEditing(s) },
          ...(s.status === 2 ? [{ key: 'review', label: SCT.review, icon: 'check-circle' as const, onSelect: () => void reviewSub(api, s).then((ok) => ok && refresh()) }] : []),
          s.status === 1
            ? { key: 'off', label: SCT.disable, icon: 'minus' as const, onSelect: () => void toggleSub(api, s, false).then((ok) => ok && refresh()) }
            : { key: 'on', label: SCT.enable, icon: 'plus' as const, onSelect: () => void toggleSub(api, s, true).then((ok) => ok && refresh()) },
          { type: 'separator', key: 's' },
          { key: 'del', label: SCT.del, icon: 'trash', danger: true, onSelect: () => void deleteSub(api, s).then((ok) => ok && refresh()) },
        ];
        return <RowActions items={items} label={T.more} />;
      },
    });
  }

  return (
    <Card
      title={T.subs}
      sub={T.subsSub}
      tools={
        <span className="gp-row-actions">
          {q.data && q.data.total > rows.length && <TextLink to={`/sub-channels?merchant_id=${mid}`}>{T.subsAll}</TextLink>}
          {editable && (
            <Button size="sm" icon="plus" onClick={() => setEditing('new')}>
              {T.addSub}
            </Button>
          )}
        </span>
      }
    >
      <Table columns={columns} rows={rows} rowKey="id" loading={q.isLoading} empty={T.subsEmpty} caption={T.subs} />
      {editing !== null && (
        <SubChannelEditor
          api={api}
          sub={editing === 'new' ? null : editing}
          merchantId={mid}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            refresh();
          }}
        />
      )}
    </Card>
  );
}
