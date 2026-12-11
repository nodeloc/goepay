import { Alert, Button, Card, FormField, IconButton, Input, StatusBadge, Table, confirm, errorMessage, formatTime, toast, useApi, type Column } from '@goepay/ui';
import { useState, type FormEvent } from 'react';
import { useGet, useInvalidate } from '../../lib/query';
import type { Domain, DomainList } from '../../types';

const T = {
  title: '授权域名',
  sub: (n: number, max: number) => `已添加 ${n} / ${max} 个`,
  checkOn: '平台已开启授权域名校验：只有审核通过的域名才能发起支付。',
  checkOff: '平台当前未校验授权域名，这里的域名仅作登记，不影响下单。',
  add: '添加域名',
  domain: '域名',
  placeholder: '如 shop.example.com，也可以直接粘贴网址',
  help: '可以粘贴带协议、端口、路径的地址，系统会自动规整为主机名；不支持 IP、通配符。新域名需要平台审核',
  required: '请输入域名',
  added: '域名已添加，等待审核',
  full: (max: number) => `最多添加 ${max} 个域名`,
  colDomain: '域名',
  colStatus: '审核状态',
  colCreated: '添加时间',
  colAct: '操作',
  del: '删除',
  delTitle: '删除授权域名？',
  delContent: (d: string) => `删除后，来自 ${d} 的支付请求在开启域名校验时会被拒绝。`,
  deleted: '域名已删除',
  caption: '授权域名列表',
  empty: '还没有添加授权域名',
};

/** 授权域名（GET/POST/DELETE /developer/domains）。 */
export default function Domains() {
  const api = useApi();
  const invalidate = useInvalidate();
  const q = useGet<DomainList>('/developer/domains');
  const [domain, setDomain] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const data = q.data;
  const full = data ? data.items.length >= data.max : false;

  const add = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    const v = domain.trim();
    if (!v) return setError(T.required);
    setError(null);
    setBusy(true);
    try {
      await api.post<Domain>('/developer/domains', { domain: v });
      setDomain('');
      toast.success(T.added);
      invalidate('/developer/domains', '/overview');
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const remove = async (row: Domain) => {
    if (!(await confirm({ title: T.delTitle, content: T.delContent(row.domain), confirmText: T.del, tone: 'danger' }))) return;
    try {
      await api.delete(`/developer/domains/${row.id}`);
      toast.success(T.deleted);
      invalidate('/developer/domains', '/overview');
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const columns: Column<Domain>[] = [
    { key: 'domain', title: T.colDomain, mono: true },
    { key: 'status', title: T.colStatus, render: (r) => <StatusBadge kind="domain" value={r.status} /> },
    { key: 'created_at', title: T.colCreated, render: (r) => formatTime(r.created_at) },
    { key: 'act', title: T.colAct, actions: true, render: (r) => <IconButton icon="trash" variant="ghost" size="sm" label={`${T.del} ${r.domain}`} onClick={() => void remove(r)} /> },
  ];

  return (
    <>
      {data && <Alert tone="info">{data.domain_check ? T.checkOn : T.checkOff}</Alert>}
      <Card title={T.add}>
        <form className="mc-form mc-form--narrow" onSubmit={add} noValidate>
          <FormField label={T.domain} error={error} help={full && data ? T.full(data.max) : T.help}>
            <div className="gp-inline">
              <Input
                name="domain"
                icon="globe"
                autoComplete="off"
                autoCapitalize="none"
                spellCheck={false}
                placeholder={T.placeholder}
                disabled={full}
                value={domain}
                onValueChange={(v) => {
                  setDomain(v);
                  setError(null);
                }}
                wrapStyle={{ flex: 1, minWidth: 0 }}
              />
              <Button type="submit" variant="primary" icon="plus" loading={busy} disabled={full}>
                {T.add}
              </Button>
            </div>
          </FormField>
        </form>
      </Card>
      <Card title={T.title} sub={data ? T.sub(data.items.length, data.max) : undefined}>
        <Table caption={T.caption} columns={columns} rows={data?.items} rowKey="id" loading={q.isPending} error={q.isError ? q.error : null} onRetry={() => void q.refetch()} empty={T.empty} skeletonRows={3} />
      </Card>
    </>
  );
}
