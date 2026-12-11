import { Alert, Button, ButtonAnchor, Card, Copyable, Select, errorMessage, toast, useApi } from '@goepay/ui';
import { useState } from 'react';
import { Async } from '../../components/Async';
import { downloadFile } from '../../lib/download';
import { useGet } from '../../lib/query';
import type { PayCode as PayCodeData } from '../../types';

const T = {
  title: '固定收款码',
  sub: '付款人扫码后自行输入金额付款，款项计入商户余额',
  alt: (site: string) => `${site} 收款码`,
  off: '商户收款功能已被关闭，扫码后暂时无法付款。如有疑问请联系平台。',
  url: '收款链接',
  copyUrl: '复制收款链接',
  open: '打开收款页',
  download: '下载二维码',
  size: '图片尺寸',
  sizeOf: (n: number) => `${n} × ${n} 像素`,
  downloaded: '二维码已开始下载',
  usage: '使用说明',
  notes: ['把二维码打印或展示给付款人，对方用支持的支付 App 扫码，输入金额后完成付款。', '收款码长期有效，对应的订单类型为「收款码」，可在订单管理中按类型筛选。', '请勿把收款码用于平台禁止的业务。'],
};

const SIZES = [360, 640, 1024];

/** 收款码（GET /tools/paycode、/tools/paycode.png）。 */
export default function PayCode() {
  const api = useApi();
  const q = useGet<PayCodeData>('/tools/paycode');
  const [size, setSize] = useState(640);
  const [busy, setBusy] = useState(false);

  const download = async () => {
    if (busy) return;
    setBusy(true);
    try {
      await downloadFile(api, '/tools/paycode.png', { size, download: 1 }, 'paycode.png');
      toast.success(T.downloaded);
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Async query={q}>
      {(code) => (
        <div className="mc-cols">
          <div className="mc-col-main">
            <Card title={T.title} sub={T.sub}>
              {code.pay_status === 0 && <Alert tone="warning">{T.off}</Alert>}
              <div className="mc-qr">
                <img src={code.qrcode} alt={T.alt(code.site_name)} width={240} height={240} />
                <strong>{code.site_name}</strong>
              </div>
              <div className="mc-kv">
                <div className="mc-kv-row">
                  <div className="mc-kv-text">
                    <span className="mc-kv-title">{T.url}</span>
                    <span className="mc-kv-desc">
                      <Copyable text={code.url} mono label={T.copyUrl} />
                    </span>
                  </div>
                  <div className="mc-kv-actions">
                    <ButtonAnchor size="sm" icon="external" href={code.url} target="_blank" rel="noopener noreferrer">
                      {T.open}
                    </ButtonAnchor>
                  </div>
                </div>
                <div className="mc-kv-row">
                  <div className="mc-kv-text">
                    <span className="mc-kv-title">{T.download}</span>
                    <span className="mc-kv-desc">PNG</span>
                  </div>
                  <div className="mc-kv-actions">
                    <Select<number> inline style={{ width: 170 }} aria-label={T.size} value={size} onChange={setSize} options={SIZES.map((n) => ({ value: n, label: T.sizeOf(n) }))} />
                    <Button size="sm" variant="primary" icon="export" loading={busy} onClick={() => void download()}>
                      {T.download}
                    </Button>
                  </div>
                </div>
              </div>
            </Card>
          </div>
          <div className="mc-col-side">
            <Card title={T.usage}>
              <ul className="mc-ol">
                {T.notes.map((n) => (
                  <li key={n}>{n}</li>
                ))}
              </ul>
            </Card>
          </div>
        </div>
      )}
    </Async>
  );
}
