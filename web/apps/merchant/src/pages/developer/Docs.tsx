import { ButtonAnchor, ButtonLink, Card, Copyable, Descriptions, Table, type Column } from '@goepay/ui';
import { Async } from '../../components/Async';
import { docsUrl } from '../../lib/format';
import { useGet } from '../../lib/query';
import type { DeveloperInfo } from '../../types';

const T = {
  title: '开发文档',
  sub: '完整的接口说明、签名算法与示例代码在站点文档页',
  open: '打开开发文档',
  keys: '查看密钥信息',
  quick: '接入要点',
  steps: [
    '在「密钥信息」里取得商户 ID 与商户密钥；使用 RSA 签名时先配置商户公钥，并保存平台公钥用于验签。',
    '按文档拼装下单参数并签名，页面跳转方式提交到「页面跳转支付」地址，或由服务器请求「API 接口支付」地址。',
    '买家付款成功后，平台会向你提供的异步通知地址发送结果；校验签名与金额无误后返回 success。',
    '收不到通知时，可在「通知记录」里查看投递情况并手动重发。',
  ],
  endpoints: '接口地址',
  endpointsSub: '以下地址已包含你的站点域名，可直接复制使用',
  colName: '接口',
  colUrl: '地址',
  pid: '商户 ID',
  apiUrl: '接口根地址',
  caption: '接口地址列表',
};

/** 接口用途名称；后端新增的键按原样显示。 */
const ENDPOINT_NAMES: Record<string, string> = {
  submit: '页面跳转支付（V1）',
  mapi: 'API 接口支付（V1）',
  api: '查询与退款接口（V1）',
  v2_submit: '页面跳转支付（V2）',
  v2_create: '统一下单（V2）',
  v2_query: '订单查询（V2）',
  v2_refund: '订单退款（V2）',
};

interface Row {
  key: string;
  url: string;
}

/** API 接入 · 开发文档：站点文档入口 + 本商户的接口地址速查。 */
export default function Docs() {
  const q = useGet<DeveloperInfo>('/developer/info');
  const columns: Column<Row>[] = [
    { key: 'key', title: T.colName, render: (r) => ENDPOINT_NAMES[r.key] ?? r.key },
    { key: 'url', title: T.colUrl, render: (r) => <Copyable text={r.url} mono /> },
  ];
  return (
    <Async query={q}>
      {(info) => (
        <>
          <Card title={T.title} sub={T.sub}>
            <div className="mc-form-actions">
              <ButtonAnchor variant="primary" icon="book" href={docsUrl(info.api_url)} target="_blank" rel="noopener noreferrer">
                {T.open}
              </ButtonAnchor>
              <ButtonLink to="/developer/keys" icon="key">
                {T.keys}
              </ButtonLink>
            </div>
            <Descriptions
              items={[
                { label: T.pid, value: <Copyable text={String(info.merchant_id)} mono /> },
                { label: T.apiUrl, value: <Copyable text={info.api_url} mono /> },
              ]}
            />
          </Card>
          <Card title={T.quick}>
            <ol className="mc-ol">
              {T.steps.map((s) => (
                <li key={s}>{s}</li>
              ))}
            </ol>
          </Card>
          <Card title={T.endpoints} sub={T.endpointsSub}>
            <Table caption={T.caption} columns={columns} rows={Object.entries(info.endpoints).map(([key, url]) => ({ key, url }))} rowKey="key" />
          </Card>
        </>
      )}
    </Async>
  );
}
