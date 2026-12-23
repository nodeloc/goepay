/**
 * 组件陈列页（仅开发环境：/admin/_kitchen）。
 * 把 @goepay/ui 的全部组件与图表摆出来，供深/浅主题、宽/窄屏下肉眼核对。
 * 这里的数据全部是虚构的演示数据。生产构建不包含本文件。
 */
import {
  Alert,
  Avatar,
  BarChart,
  Button,
  ButtonLink,
  Card,
  Checkbox,
  Chip,
  ConfirmDialog,
  CopyButton,
  Copyable,
  DateRangePicker,
  Delta,
  Descriptions,
  DonutChart,
  Drawer,
  Dropdown,
  Empty,
  ErrorState,
  FilterBar,
  FormField,
  GaugeChart,
  ICON_NAMES,
  Icon,
  IconButton,
  Input,
  Kbd,
  LineChart,
  Loading,
  LogoAnimated,
  LogoFull,
  LogoMark,
  Modal,
  Money,
  PageHeader,
  Pagination,
  PasswordInput,
  PayMethod,
  ProgressBar,
  RadioGroup,
  RowActions,
  STATUS,
  SearchInput,
  Segmented,
  Select,
  Skeleton,
  Sparkline,
  Spinner,
  StatCard,
  StatGrid,
  StatusBadge,
  Switch,
  TabPanel,
  Table,
  TableTools,
  Tabs,
  Tag,
  TextLink,
  Textarea,
  TwoLine,
  confirm,
  ellipsisMiddle,
  formatMoney,
  formatRate,
  formatRelative,
  formatTime,
  maskAccount,
  maskEmail,
  maskPhone,
  maskSecret,
  toast,
  useTheme,
  type Column,
  type DateRange,
  type SortState,
  type StatusKind,
  type ThemeMode,
} from '@goepay/ui';
import { useState, type ReactNode } from 'react';

interface DemoOrder {
  trade_no: string;
  out_trade_no: string;
  merchant_id: number;
  site: string;
  name: string;
  amount: string;
  pay_type: string;
  created_at: string;
  paid_at: string | null;
  status: number;
}

const ORDERS: DemoOrder[] = [
  { trade_no: '2026121009150100001', out_trade_no: 'demo_9c1e4b07d2a5', merchant_id: 1000, site: 'shop.example.com', name: '演示商品：标准版月付', amount: '49.00', pay_type: 'alipay', created_at: '2026-12-10T09:15:01+08:00', paid_at: '2026-12-10T09:15:22+08:00', status: 1 },
  { trade_no: '2026121009120500002', out_trade_no: 'demo_51f0aa3c8e2d', merchant_id: 1001, site: 'mail.example.net', name: '演示商品：专业版年付', amount: '1299.00', pay_type: 'wxpay', created_at: '2026-12-10T09:12:05+08:00', paid_at: '2026-12-10T09:12:40+08:00', status: 1 },
  { trade_no: '2026121009084400003', out_trade_no: 'demo_7d22c90b1fe6', merchant_id: 1000, site: 'shop.example.com', name: '演示商品：标准版月付', amount: '49.00', pay_type: 'alipay', created_at: '2026-12-10T09:08:44+08:00', paid_at: null, status: 0 },
  { trade_no: '2026121008573000004', out_trade_no: 'demo_e83b6a1d0c9f', merchant_id: 1002, site: 'cloud.example.org', name: '演示商品：流量包 100G', amount: '68.00', pay_type: 'qqpay', created_at: '2026-12-10T08:57:30+08:00', paid_at: '2026-12-10T08:58:02+08:00', status: 2 },
  { trade_no: '2026121008411200005', out_trade_no: 'demo_0a6f2e9b4d1c', merchant_id: 1003, site: 'notes.example.com', name: '演示商品：年度会员', amount: '298.00', pay_type: 'bank', created_at: '2026-12-10T08:41:12+08:00', paid_at: '2026-12-10T08:41:50+08:00', status: 3 },
];

const DAYS = ['12-04', '12-05', '12-06', '12-07', '12-08', '12-09', '12-10'];
const DAYS30 = Array.from({ length: 30 }, (_, i) => {
  const d = new Date(2026, 10, 11 + i);
  return `${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
});
const wave = (i: number, base: number, amp: number, phase = 0) => Math.round(base + amp * Math.sin(i / 3 + phase) + ((i * 37) % 11) * (amp / 12));
const yuan = (n: number) => formatMoney(n.toFixed(2));

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <Card as="section" title={title}>
      {children}
    </Card>
  );
}

function Row({ children }: { children: ReactNode }) {
  return <div className="pa-row">{children}</div>;
}

export default function Kitchen() {
  const theme = useTheme();
  const [seg, setSeg] = useState('7d');
  const [sel, setSel] = useState<string>('');
  const [radio, setRadio] = useState('md5');
  const [checked, setChecked] = useState(true);
  const [on, setOn] = useState(true);
  const [range, setRange] = useState<DateRange>({ from: '2026-12-04', to: '2026-12-10' });
  const [kw, setKw] = useState('');
  const [tab, setTab] = useState('info');
  const [vtab, setVtab] = useState('basic');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(10);
  const [selected, setSelected] = useState<(string | number)[]>(['2026121009120500002']);
  const [sort, setSort] = useState<SortState | null>({ key: 'created_at', order: 'desc' });
  const [modal, setModal] = useState(false);
  const [drawer, setDrawer] = useState(false);
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [threeMinAgo] = useState(() => Date.now() - 3 * 60_000);

  const columns: Column<DemoOrder>[] = [
    { key: 'trade_no', title: '系统订单号', subTitle: '商户订单号', render: (r) => <TwoLine top={<TextLink to="#" mono>{r.trade_no}</TextLink>} bottom={<span className="pa-mono">{r.out_trade_no}</span>} /> },
    { key: 'merchant', title: '商户号', subTitle: '网站域名', render: (r) => <TwoLine top={<TextLink to="#">{r.merchant_id}</TextLink>} bottom={r.site} /> },
    { key: 'name', title: '商品名称', subTitle: '订单金额', render: (r) => <TwoLine top={r.name} bottom={<Money value={r.amount} accent />} /> },
    { key: 'amount', title: '实际支付', align: 'right', sortable: true, render: (r) => (r.status === 0 ? '-' : <Money value={r.amount} />) },
    { key: 'pay_type', title: '支付方式', render: (r) => <PayMethod name={r.pay_type} /> },
    { key: 'created_at', title: '创建时间', subTitle: '完成时间', sortable: true, render: (r) => <TwoLine top={formatTime(r.created_at)} bottom={formatTime(r.paid_at)} /> },
    { key: 'status', title: '支付状态', render: (r) => <StatusBadge kind="order" value={r.status} /> },
    {
      key: 'act',
      title: '操作',
      actions: true,
      render: (r) => (
        <RowActions
          items={[
            { key: 'detail', label: '查看详情', icon: 'eye' },
            { key: 'notify', label: '重新通知', icon: 'bell', onSelect: () => toast.success(`已重新通知 ${r.trade_no}`) },
            { type: 'separator' },
            { key: 'refund', label: '退款', icon: 'undo', danger: true, disabled: r.status !== 1 },
          ]}
        />
      ),
    },
  ];

  const cur = ORDERS.map((_, i) => wave(i, 9000, 2500));
  return (
    <div className="gp-main" data-kitchen style={{ maxWidth: 1440, margin: '0 auto', width: '100%' }}>
      <PageHeader
        title="组件陈列（仅开发）"
        sub="@goepay/ui 全部组件与图表。右侧切换主题；缩窄窗口检查响应式。"
        actions={
          <Segmented<ThemeMode>
            aria-label="主题"
            value={theme.mode}
            onChange={theme.setMode}
            options={[
              { value: 'dark', label: '深色' },
              { value: 'light', label: '浅色' },
              { value: 'system', label: '跟随系统' },
            ]}
          />
        }
      />

      <Section title="Logo">
        <Row>
          <LogoMark size={40} title="GoePay" />
          <LogoMark size={40} variant="mono" />
          <span style={{ background: 'var(--brand-blue)', padding: 8, borderRadius: 8, display: 'inline-flex' }}>
            <LogoMark size={40} variant="reversed" />
          </span>
          <LogoFull size={40} />
          <span style={{ background: 'var(--brand-night)', padding: '12px 20px', borderRadius: 8, display: 'inline-flex' }}>
            <LogoFull size={40} theme="dark" />
          </span>
          <span style={{ background: 'var(--brand-cloud)', padding: '12px 20px', borderRadius: 8, display: 'inline-flex' }}>
            <LogoFull size={40} theme="light" />
          </span>
          <span style={{ background: 'var(--brand-night)', padding: '12px 20px', borderRadius: 8, display: 'inline-flex' }}>
            <LogoAnimated size={40} loop />
          </span>
        </Row>
      </Section>

      <Section title="Button / IconButton">
        <Row>
          <Button>默认</Button>
          <Button variant="primary">主要</Button>
          <Button variant="success" icon="export">
            导出
          </Button>
          <Button variant="danger" icon="undo">
            退款
          </Button>
          <Button variant="soft" icon="cart">
            统计
          </Button>
          <Button variant="text">文字按钮</Button>
          <Button iconRight="chevron-down">批量操作</Button>
          <Button disabled>禁用</Button>
          <Button variant="primary" loading>
            提交中
          </Button>
          <ButtonLink to="#" variant="text" size="sm">
            全部订单
          </ButtonLink>
        </Row>
        <Row>
          <Button size="sm">小号</Button>
          <Button size="sm" variant="primary" icon="plus">
            新增商户
          </Button>
          <Button size="lg" variant="primary">
            大号（登录）
          </Button>
          <IconButton icon="refresh" label="刷新" />
          <IconButton icon="columns" label="列设置" size="sm" />
          <IconButton icon="refresh" label="刷新（幽灵）" variant="ghost" />
          <IconButton icon="more" label="更多操作" variant="more" />
          <CopyButton text="2026121009150100001" label="复制订单号" />
          <Dropdown
            aria-label="批量操作"
            items={[
              { type: 'label', label: '对已选订单' },
              { key: 'notify', label: '批量重新通知', icon: 'bell', onSelect: () => toast.info('已加入通知队列') },
              { key: 'export', label: '导出所选', icon: 'export' },
              { type: 'separator' },
              { key: 'freeze', label: '冻结', icon: 'lock', danger: true },
            ]}
            trigger={(p) => (
              <Button {...p} iconRight="chevron-down">
                下拉菜单
              </Button>
            )}
          />
        </Row>
      </Section>

      <Section title="表单控件">
        <div className="gp-form-grid">
          <FormField label="站点名称" required>
            <Input defaultValue="GoePay 演示站" />
          </FormField>
          <FormField label="站点域名" required help="不含协议头与路径">
            <Input prefix="https://" defaultValue="pay.example.com" />
          </FormField>
          <FormField label="默认商户费率">
            <Input suffix="%" defaultValue="3.5" inputMode="decimal" />
          </FormField>
          <FormField label="单笔最高金额" error="不能低于单笔最低金额">
            <Input prefix="¥" defaultValue="0.00" />
          </FormField>
          <FormField label="账号（带图标）">
            <Input icon="user" placeholder="请输入账号" />
          </FormField>
          <FormField label="密码">
            <PasswordInput icon="lock" defaultValue="demo-password" autoComplete="off" />
          </FormField>
          <FormField label="禁用">
            <Input disabled defaultValue="不可编辑" />
          </FormField>
          <FormField label="搜索">
            <SearchInput placeholder="投诉单号 / 订单号 / 商户" value={kw} onValueChange={setKw} onSearch={(v) => toast.info(`搜索：${v || '（空）'}`)} />
          </FormField>
          <FormField label="回调重试策略">
            <Select
              value={sel}
              onChange={setSel}
              options={[
                { value: '', label: '全部' },
                { value: 'a', label: '15s / 1m / 5m / 30m / 2h' },
                { value: 'b', label: '1m / 5m / 30m' },
                { value: 'c', label: '不重试', disabled: true },
              ]}
            />
          </FormField>
          <FormField label="支付状态（字典生成）">
            <Select value="1" onChange={() => undefined} options={Object.entries(STATUS.order).map(([value, m]) => ({ value, label: m.label }))} />
          </FormField>
          <FormField label="创建时间">
            <DateRangePicker value={range} onChange={setRange} />
          </FormField>
          <FormField label="签名方式">
            <RadioGroup
              aria-label="签名方式"
              value={radio}
              onChange={setRadio}
              options={[
                { value: 'md5', label: 'MD5' },
                { value: 'rsa', label: 'RSA2' },
                { value: 'both', label: '两者都支持' },
              ]}
            />
          </FormField>
        </div>
        <FormField label="网站公告" help="显示在商户中心首页">
          <Textarea defaultValue="演示公告：系统将于周日 02:00–04:00 升级，期间暂停结算打款，支付不受影响。" />
        </FormField>
        <Row>
          <Checkbox label="7 天内自动登录" checked={checked} onCheckedChange={setChecked} />
          <Checkbox label="半选" indeterminate onChange={() => undefined} checked={false} />
          <Checkbox label="禁用" disabled />
          <Switch label="开放商户注册" checked={on} onCheckedChange={setOn} />
          <Switch label="禁用" disabled />
          <Segmented
            aria-label="时间范围"
            value={seg}
            onChange={setSeg}
            options={[
              { value: 'today', label: '今日' },
              { value: '7d', label: '近7日' },
              { value: '30d', label: '近30日' },
            ]}
          />
        </Row>
      </Section>

      <FilterBar onSubmit={() => toast.info('查询')} onReset={() => toast.info('重置')}>
        <FormField layout="inline" label="商户号">
          <Input placeholder="商户号" />
        </FormField>
        <FormField layout="inline" label="结算状态">
          <Select value="" onChange={() => undefined} options={[{ value: '', label: '全部' }]} />
        </FormField>
        <FormField layout="inline" label="申请时间">
          <DateRangePicker value={range} onChange={setRange} style={{ flex: 1 }} />
        </FormField>
      </FilterBar>

      <Section title="Tag / StatusBadge / 小部件">
        <Row>
          <Tag tone="success">已支付</Tag>
          <Tag tone="info">未支付</Tag>
          <Tag tone="warning">已退款</Tag>
          <Tag tone="danger">支付失败</Tag>
          <Tag tone="neutral">已关闭</Tag>
          <Tag tone="info" plain>
            VIP
          </Tag>
          <Tag tone="danger" outline>
            描边
          </Tag>
          <Chip>当面付 #1 · 60</Chip>
          <Kbd>Ctrl K</Kbd>
          <Avatar name="管理员" />
          <Avatar name="演示商户" size="lg" />
          <PayMethod name="alipay" />
          <PayMethod name="wxpay" />
          <PayMethod name="qqpay" />
          <PayMethod name="bank" />
          <PayMethod name="jdpay" showName="京东支付" />
          <PayMethod name="paypal" showName="PayPal" />
          <PayMethod name="douyinpay" showName="抖音支付" />
          <PayMethod name="stripe" showName="国际支付" />
          <PayMethod name="usdt" showName="USDT" />
          <PayMethod name="custom" showName="自定义方式" />
          <Spinner />
          <Delta value="+8.2%" dir="up" />
          <Delta value="-2.1%" dir="down" />
        </Row>
        {(Object.keys(STATUS) as StatusKind[]).map((kind) => (
          <Row key={kind}>
            <span className="pa-mono pa-muted" style={{ width: 132 }}>
              {kind}
            </span>
            {Object.keys(STATUS[kind])
              .filter((v) => v !== 'true' && v !== 'false')
              .map((v) => (
                <StatusBadge key={v} kind={kind} value={v} />
              ))}
          </Row>
        ))}
        <Alert tone="info" title="结算规则">
          每日 02:00 按 T+1 自动生成结算单，手动申请的结算需要审核后打款。
        </Alert>
        <Alert tone="success" title="保存成功">
          配置已生效。
        </Alert>
        <Alert tone="warning" title="3 笔退款等待审核" action={<Button size="sm">去处理</Button>}>
          超过 24 小时未审核的退款会自动驳回。
        </Alert>
        <Alert tone="danger" title="通道异常：演示通道 #6 已自动暂停" onClose={() => undefined}>
          连续 12 笔返回“签名错误”，新订单已切换到备用通道。
        </Alert>
      </Section>

      <StatGrid minWidth={240} aria-label="KPI 卡片">
        <StatCard label="今日交易额(元)" value={formatMoney('12846')} icon="coin" foot={<>较昨日同时段 <Delta value="+8.2%" dir="up" /></>}>
          <Sparkline data={[3, 7.6, 9.1, 24.4, 22, 29, 19.5]} color="chart-1" />
        </StatCard>
        <StatCard label="今日订单" value="286" icon="order" foot={<>订单总数 <b>18,402</b></>}>
          <Sparkline data={[6, 10, 8, 20, 17, 27, 23]} color="chart-6" />
        </StatCard>
        <StatCard label="支付成功率" value="91.3%" icon="check-circle" foot={<>较昨日 <Delta value="-2.1%" dir="down" /></>}>
          <Sparkline data={[22, 20, 26, 17, 21, 20, 10]} color="chart-2" />
        </StatCard>
        <StatCard label="待审核结算(元)" value={formatMoney('3180')} tone="warning" icon="wallet" foot={<><b>5</b> 笔，来自 3 个商户</>} />
        <StatCard label="加载中" value="" loading foot="骨架占位" />
      </StatGrid>

      <Card>
        <TableTools
          extra={
            <>
              <IconButton icon="refresh" label="刷新" size="sm" />
              <IconButton icon="columns" label="列设置" size="sm" />
            </>
          }
        >
          <Button size="sm" variant="soft" icon="cart">
            统计
          </Button>
          <Button size="sm" variant="success" icon="export">
            导出
          </Button>
          <span style={{ fontSize: 12, color: 'var(--ink-muted)', marginLeft: 8 }}>
            已选 <b style={{ color: 'var(--ink)' }}>{selected.length}</b> 项 · 排序 {sort ? `${sort.key} ${sort.order}` : '无'}
          </span>
        </TableTools>
        <Table caption="演示订单" columns={columns} rows={ORDERS} rowKey="trade_no" selection={{ selected, onChange: setSelected, disabled: (r) => r.status === 3 }} sort={sort} onSortChange={setSort} />
        <Pagination page={page} pageSize={pageSize} total={1846} onPageChange={setPage} onPageSizeChange={setPageSize} />
      </Card>

      <div className="gp-split">
        <Card title="表格 · 加载中" style={{ flex: '1 1 320px' }}>
          <Table columns={columns.slice(3, 7)} rows={[]} rowKey="trade_no" loading skeletonRows={3} />
        </Card>
        <Card title="表格 · 空" style={{ flex: '1 1 320px' }}>
          <Table columns={columns.slice(3, 7)} rows={[]} rowKey="trade_no" empty="没有符合条件的订单" />
        </Card>
        <Card title="表格 · 错误" style={{ flex: '1 1 320px' }}>
          <Table columns={columns.slice(3, 7)} rows={[]} rowKey="trade_no" error={new Error('服务器开小差了，请稍后重试')} onRetry={() => toast.info('重试')} />
        </Card>
      </div>

      <div className="gp-split">
        <Card title="Tabs / Descriptions" style={{ flex: '3 1 520px' }}>
          <Tabs
            aria-label="订单详情分区"
            idBase="kt"
            value={tab}
            onChange={setTab}
            items={[
              { key: 'info', label: '订单信息' },
              { key: 'notify', label: '回调通知', count: 2 },
              { key: 'log', label: '操作日志' },
              { key: 'off', label: '禁用', disabled: true },
            ]}
          />
          <TabPanel idBase="kt" tabKey="info" value={tab}>
            <Descriptions
              columns={2}
              items={[
                { label: '系统订单号', value: <Copyable text="2026121009120500002" mono label="复制订单号" /> },
                { label: '商户订单号', value: 'demo_51f0aa3c8e2d', mono: true },
                { label: '商户号', value: <TextLink to="#">1001 mail.example.net</TextLink> },
                { label: '订单金额', value: <Money value="1299.00" plain /> },
                { label: '支付方式', value: <PayMethod name="wxpay" /> },
                { label: '付款账号', value: ellipsisMiddle('o7Lq3tDEMOopenidX2wQ'), mono: true },
                { label: '付款 IP', value: '192.0.2.157', mono: true },
                { label: '创建时间', value: formatTime('2026-12-10T09:12:05+08:00') },
                { label: '异步通知地址', value: 'https://mail.example.net/api/pay/notify', mono: true, wide: true },
              ]}
            />
          </TabPanel>
          <TabPanel idBase="kt" tabKey="notify" value={tab}>
            <Empty>还没有通知记录</Empty>
          </TabPanel>
          <TabPanel idBase="kt" tabKey="log" value={tab}>
            <Loading />
          </TabPanel>
        </Card>
        <div className="gp-stack" style={{ flex: '2 1 320px' }}>
          <Card title="金额明细">
            <Descriptions
              alignRight
              items={[
                { label: '订单金额', value: yuan(1299) },
                { label: `商户费率 ${formatRate('3.00')}`, value: <span style={{ color: 'var(--danger-text)' }}>{formatMoney('-38.97')}</span> },
                { label: '商户分成', value: <b>{yuan(1260.03)}</b> },
              ]}
            />
          </Card>
          <Card title="format / mask">
            <Descriptions
              items={[
                { label: 'formatMoney', value: `${formatMoney('1234567.8')} · ${formatMoney('12.3', { sign: true })} · ${formatMoney(null)}`, mono: true },
                { label: 'formatRelative', value: formatRelative(threeMinAgo) },
                { label: 'maskPhone', value: maskPhone('13800002046'), mono: true },
                { label: 'maskEmail', value: maskEmail('zhaokai@example.com'), mono: true },
                { label: 'maskSecret', value: maskSecret('a8f2d0c4b6e81f3a5c7d9e0b2a4c3c91'), mono: true },
                { label: 'maskAccount', value: maskAccount('6214830000006612'), mono: true },
              ]}
            />
          </Card>
        </div>
      </div>

      <div className="gp-split">
        <Card title="纵向 Tabs（设置页分类）" style={{ flex: '1 1 180px', padding: 8, gap: 2 }}>
          <Tabs
            aria-label="设置分类"
            variant="vertical"
            value={vtab}
            onChange={setVtab}
            items={[
              { key: 'basic', label: '基本设置' },
              { key: 'pay', label: '支付设置' },
              { key: 'notify', label: '通知设置' },
              { key: 'security', label: '安全设置' },
            ]}
          />
        </Card>
        <Card title="弹层" style={{ flex: '3 1 420px' }}>
          <Row>
            <Button onClick={() => setModal(true)}>Modal</Button>
            <Button onClick={() => setDrawer(true)}>Drawer</Button>
            <Button onClick={() => setConfirmOpen(true)}>ConfirmDialog</Button>
            <Button
              variant="danger"
              onClick={async () => {
                const ok = await confirm({ title: '确认退款？', content: '将原路退回 ¥49.00，操作不可撤销。', tone: 'danger', confirmText: '确认退款' });
                toast[ok ? 'success' : 'info'](ok ? '已提交退款' : '已取消');
              }}
            >
              confirm()
            </Button>
            <Button onClick={() => toast.success('已保存')}>toast.success</Button>
            <Button onClick={() => toast.error('保存失败：费率必须在 0–100 之间')}>toast.error</Button>
            <Button onClick={() => toast.warning('通道限额即将用尽')}>toast.warning</Button>
            <Button onClick={() => toast.info('已复制到剪贴板')}>toast.info</Button>
          </Row>
          <div className="pa-toasts" style={{ alignItems: 'flex-start' }}>
            <div className="pa-toast pa-toast--success" role="presentation">
              <Icon name="check-circle" />
              <span>静态示例：已保存，由 admin 修改</span>
            </div>
          </div>
          <Row>
            <span style={{ width: 200 }}>
              <ProgressBar label="今日限额" value={0.108} />
            </span>
            <span style={{ width: 200 }}>
              <ProgressBar label="排行" value={0.62} size="md" />
            </span>
            <span style={{ width: 200 }}>
              <ProgressBar label="漏斗" value={0.918} size="lg" color="chart-5" />
            </span>
            <Skeleton width={160} />
            <Skeleton width={28} height={28} circle />
          </Row>
          <div className="gp-split">
            <Empty action={<Button size="sm">新增</Button>} />
            <ErrorState error={new Error('网络异常，请检查连接后重试')} onRetry={() => undefined} />
          </div>
        </Card>
      </div>

      <div className="gp-split" style={{ alignItems: 'stretch' }}>
        <Card title="LineChart · 多序列" sub="最近7日各支付方式的成功交易额，单位：元" style={{ flex: '2 1 560px' }}>
          <LineChart
            title="近7日交易额折线图"
            labels={DAYS}
            valueFormat={yuan}
            series={[
              { name: '支付宝', data: [5100, 6230, 5670, 7920, 6920, 8950, 8420], color: 'chart-1' },
              { name: '微信支付', data: [3850, 3520, 4420, 4960, 5560, 4720, 3526], color: 'chart-2' },
              { name: '总计', data: [9690, 10570, 10860, 13780, 13330, 14660, 12846], color: 'chart-total' },
            ]}
          />
        </Card>
        <Card title="DonutChart" sub="各支付方式的交易额占比" style={{ flex: '1 1 300px' }}>
          <DonutChart
            title="今日交易额占比"
            centerValue="¥12,846"
            centerLabel="今日交易额"
            valueFormat={yuan}
            data={[
              { name: '支付宝', value: 8420 },
              { name: '微信支付', value: 3526 },
              { name: 'QQ钱包', value: 520 },
              { name: '银行卡', value: 380 },
            ]}
          />
        </Card>
      </div>

      <Card title="LineChart · 面积 + 对比周期（960×250）" sub="近30日每日成功交易额，虚线为上一周期">
        <LineChart
          title="近30日交易额面积图"
          width={960}
          height={250}
          legend="left"
          labels={DAYS30}
          valueFormat={yuan}
          series={[
            { name: '本期', data: DAYS30.map((_, i) => wave(i, 11000, 3000) + i * 120), color: 'chart-1', area: true },
            { name: '上一周期', data: DAYS30.map((_, i) => wave(i, 9500, 1600, 2)), color: 'chart-axis', dashed: true },
          ]}
        />
      </Card>

      <div className="gp-split" style={{ alignItems: 'stretch' }}>
        <Card title="BarChart · 分组" sub="最近7日手续费利润，单位：元" style={{ flex: '1 1 360px' }}>
          <BarChart
            title="近7日手续费利润柱状图"
            legend="left"
            labels={DAYS}
            valueFormat={yuan}
            series={[
              { name: '支付宝', data: [20.5, 25, 22.7, 31.7, 27.7, 35.8, 33.7], color: 'chart-1' },
              { name: '微信支付', data: [15.4, 14.1, 17.7, 19.8, 22.2, 18.9, 14.1], color: 'chart-2' },
            ]}
          />
        </Card>
        <Card title="BarChart · 堆叠" sub="近7日每日创建的订单，按支付状态" style={{ flex: '1 1 360px' }}>
          <BarChart
            title="近7日订单状态堆叠柱状图"
            stacked
            intervals={3}
            legend="left"
            labels={DAYS}
            series={[
              { name: '已支付', data: [242, 251, 247, 263, 258, 271, 261], color: 'chart-2' },
              { name: '未支付', data: [19, 16, 21, 18, 17, 20, 19], color: 'chart-axis' },
              { name: '支付失败', data: [5, 3, 6, 4, 5, 7, 6], color: 'chart-5' },
            ]}
          />
        </Card>
        <div className="gp-stack" style={{ flex: '1 1 300px' }}>
          <Card title="GaugeChart" sub="今日已支付 ÷ 已创建，低于 80% 告警">
            <GaugeChart title="支付成功率" value={0.913} label="261 / 286 笔" marks={[0.6, 0.8]} warnBelow={0.8} />
          </Card>
          <Card title="BarChart · 迷你" sub="成功金额，单位：元">
            <BarChart title="近7日交易额" width={320} height={124} yAxis={false} labelMax labels={DAYS} series={[{ name: '交易额', data: cur.concat([5310, 4820]).slice(0, 7) }]} />
          </Card>
        </div>
      </div>

      <Section title={`Icon（${ICON_NAMES.length} 个）`}>
        <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(112px, 1fr))', gap: 8 }}>
          {ICON_NAMES.map((n) => (
            <span key={n} style={{ display: 'flex', alignItems: 'center', gap: 8, fontSize: 12 }} className="pa-muted">
              <Icon name={n} size={18} style={{ color: 'var(--ink)' }} />
              {n}
            </span>
          ))}
        </div>
      </Section>

      <Modal
        open={modal}
        onClose={() => setModal(false)}
        title="审核商户"
        footer={
          <>
            <Button onClick={() => setModal(false)}>取消</Button>
            <Button variant="primary" onClick={() => setModal(false)}>
              通过
            </Button>
          </>
        }
      >
        <Descriptions
          items={[
            { label: '商户', value: '1004 演示商户' },
            { label: '域名', value: 'demo.example.com', mono: true },
          ]}
        />
        <FormField label="审核备注">
          <Textarea data-autofocus placeholder="可选" />
        </FormField>
        <FormField label="用户组">
          <Select
            value="0"
            onChange={() => undefined}
            options={[
              { value: '0', label: '默认用户组' },
              { value: '1', label: 'VIP' },
            ]}
          />
        </FormField>
      </Modal>
      <Drawer
        open={drawer}
        onClose={() => setDrawer(false)}
        title="订单预览"
        footer={
          <Button variant="primary" onClick={() => setDrawer(false)}>
            知道了
          </Button>
        }
      >
        <Descriptions
          items={[
            { label: '系统订单号', value: ORDERS[0].trade_no, mono: true },
            { label: '金额', value: formatMoney(ORDERS[0].amount) },
            { label: '状态', value: <StatusBadge kind="order" value={1} /> },
          ]}
        />
      </Drawer>
      <ConfirmDialog
        open={confirmOpen}
        title="驳回结算？"
        tone="danger"
        confirmText="驳回"
        onCancel={() => setConfirmOpen(false)}
        onConfirm={async () => {
          await new Promise((r) => setTimeout(r, 800));
          setConfirmOpen(false);
          toast.success('已驳回，金额已退回商户余额');
        }}
      >
        驳回后 ¥1,286.00 将退回商户可用余额。
      </ConfirmDialog>
    </div>
  );
}
