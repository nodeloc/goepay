import { Alert, Button, CopyButton, IconButton, Modal, Segmented, Tag, TextLink, errorMessage, formatCount, toast, useApi, type QueryParams } from '@goepay/ui';
import { useState, useSyncExternalStore, type ReactNode } from 'react';
import { downloadFile } from '../lib/download';
import { balanceBizLabel, merchantText } from '../lib/options';
import { useDict } from '../lib/query';

// ---------- 一次性密钥展示 ----------

export interface SecretOptions {
  title: ReactNode;
  /** 说明（默认提示「只显示这一次」） */
  note?: ReactNode;
  items: { label: ReactNode; value: string }[];
}

let secrets: (SecretOptions & { id: number; resolve: () => void })[] = [];
let sid = 0;
const ssubs = new Set<() => void>();
const semit = () => ssubs.forEach((s) => s());

/** 展示一次性明文（新建商户的 API 密钥、重置出的随机密码）：可复制，关闭后不再显示。 */
export function showSecret(opts: SecretOptions): Promise<void> {
  return new Promise((resolve) => {
    secrets = [...secrets, { ...opts, id: ++sid, resolve }];
    semit();
  });
}

export function SecretHost() {
  const list = useSyncExternalStore(
    (cb) => {
      ssubs.add(cb);
      return () => ssubs.delete(cb);
    },
    () => secrets,
    () => secrets,
  );
  return (
    <>
      {list.map((s) => {
        const close = () => {
          secrets = secrets.filter((x) => x.id !== s.id);
          s.resolve();
          semit();
        };
        return (
          <Modal
            key={s.id}
            open
            title={s.title}
            width={520}
            closeOnScrim={false}
            onClose={close}
            footer={
              <Button variant="primary" onClick={close} data-autofocus>
                我已妥善保存
              </Button>
            }
          >
            <div className="ad-form">
              <Alert tone="warning">{s.note ?? '明文只显示这一次，关闭后无法再次查看，请立即复制并妥善保存。'}</Alert>
              {s.items.map((it, i) => (
                <div key={i} className="ad-form-section" style={{ gap: 6 }}>
                  <span className="pa-label">{it.label}</span>
                  <div className="ad-secret">
                    <span>{it.value}</span>
                    <CopyButton text={it.value} />
                  </div>
                </div>
              ))}
            </div>
          </Modal>
        );
      })}
    </>
  );
}

// ---------- 遮挡显示 ----------

/** 敏感信息默认遮挡，点眼睛图标显示原文（手机号、邮箱、收款账号）。 */
export function Masked({ value, mask, mono }: { value: string | null | undefined; mask: (v: string) => string; mono?: boolean }) {
  const [show, setShow] = useState(false);
  if (!value) return <span>-</span>;
  return (
    <span className="ad-masked">
      <span className={mono ? 'pa-mono' : undefined}>{show ? value : mask(value)}</span>
      <IconButton icon={show ? 'eye-off' : 'eye'} label={show ? '隐藏' : '显示'} variant="ghost" size="sm" onClick={() => setShow((s) => !s)} />
    </span>
  );
}

// ---------- 状态页签 ----------

export interface StatusTabItem {
  value: string;
  label: string;
  /** 取 status_counts 的下标；不给则不显示数量 */
  countIndex?: number;
}

/**
 * 状态快捷筛选（分段选择 + 数量，design/admin/Refunds.dc.html 的样式）。数量来自列表接口的
 * `status_counts`（全表计数），「全部」的数量为各状态之和。
 */
export function StatusTabs({ items, value, counts, onChange, label }: { items: StatusTabItem[]; value: string; counts?: number[]; onChange: (v: string) => void; label: string }) {
  const sum = counts?.reduce((a, b) => a + b, 0);
  return (
    <div className="ad-seg-scroll">
      <Segmented
        aria-label={label}
        value={value}
        onChange={onChange}
        options={items.map((it) => {
          const n = counts ? (it.countIndex !== undefined ? counts[it.countIndex] : it.value === '' ? sum : undefined) : undefined;
          return {
            value: it.value,
            label: (
              <>
                {it.label}
                {n !== undefined && <span className="ad-seg-count">{formatCount(n)}</span>}
              </>
            ),
          };
        })}
      />
    </div>
  );
}

// ---------- 导出 ----------

/** 导出 CSV 按钮：带上当前筛选条件下载；失败时把后端 msg 提示出来。 */
export function ExportButton({ path, params, label = '导出', size = 'sm' }: { path: string; params?: QueryParams; label?: string; size?: 'sm' | 'md' }) {
  const api = useApi();
  const [busy, setBusy] = useState(false);
  const run = async () => {
    setBusy(true);
    try {
      const clean: QueryParams = { ...params };
      delete clean.page;
      delete clean.page_size;
      await downloadFile(api, path, clean, 'export.csv');
      toast.success('已开始下载');
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Button size={size} variant="success" icon="export" loading={busy} onClick={() => void run()}>
      {label}
    </Button>
  );
}

// ---------- 链接 ----------

/** 商户链接：`1012 shop@example.com` → 商户详情。ID 为 0 显示「平台」。 */
export function MerchantLink({ id, name }: { id: number | null | undefined; name?: string | null }) {
  if (!id) return <span>{merchantText(id, name)}</span>;
  return <TextLink to={`/merchants/${id}`}>{merchantText(id, name)}</TextLink>;
}

/** 订单链接（等宽）。 */
export function OrderLink({ tradeNo }: { tradeNo: string | null | undefined }) {
  if (!tradeNo) return <span>-</span>;
  return (
    <TextLink to={`/orders/${tradeNo}`} mono>
      {tradeNo}
    </TextLink>
  );
}

/** 表格工具条右侧的刷新按钮。 */
export function RefreshButton({ onClick, busy }: { onClick: () => void; busy?: boolean }) {
  return <IconButton icon="refresh" label="刷新" size="sm" onClick={onClick} disabled={busy} />;
}

/** 资金流水类型标签（收入绿色、支出中性）。 */
export function BalanceBiz({ type, direction }: { type: string; direction: number }) {
  const dict = useDict();
  return (
    <Tag tone={direction === 1 ? 'success' : 'neutral'} plain>
      {balanceBizLabel(dict, type)}
    </Tag>
  );
}
