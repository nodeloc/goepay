import { Alert, Card } from '@goepay/ui';
import { Async } from '../../components/Async';
import { PayOrderForm } from '../../components/PayOrderForm';
import { compareAmount } from '../../lib/format';
import { useGet } from '../../lib/query';
import type { ToolsConfig } from '../../types';

const T = {
  title: '测试支付',
  sub: (max: string) => `发起一笔真实的小额订单，检查支付通道是否正常。单笔最多 ¥${max}`,
  submit: '发起测试支付',
  closed: '平台暂未开放测试支付。',
  inactive: '账号当前不是正常状态（待审核或已停用），暂时不能发起测试支付。',
  about: '说明',
  notes: [
    '测试支付会创建一笔真实订单并实际扣款，支付成功后资金按正常订单入账。',
    '平台可能指定专门的「测试收款商户」。这种情况下测试订单记在该商户名下，不会出现在你的订单列表里。',
    '正式接入请使用「API 接入」里的商户 ID 与密钥，通过接口下单。',
  ],
};

const PRESETS = ['0.01', '1.00', '10.00', '100.00'];

/** 测试支付（GET /tools/config、POST /tools/test-pay）。 */
export default function TestPay() {
  const q = useGet<ToolsConfig>('/tools/config');
  return (
    <Async query={q}>
      {(cfg) => (
        <div className="mc-cols">
          <div className="mc-col-main">
            <PayOrderForm
              endpoint="/tools/test-pay"
              title={T.title}
              sub={T.sub(cfg.test_pay_max_amount)}
              submitText={T.submit}
              min="0.01"
              max={cfg.test_pay_max_amount}
              presets={PRESETS.filter((p) => compareAmount(p, cfg.test_pay_max_amount) <= 0)}
              payTypes={cfg.pay_types}
              disabledReason={!cfg.active ? T.inactive : !cfg.test_pay_open ? T.closed : null}
              ownOrder={false}
            />
          </div>
          <div className="mc-col-side">
            <Card title={T.about}>
              <ul className="mc-ol">
                {T.notes.map((n) => (
                  <li key={n}>{n}</li>
                ))}
              </ul>
              {!cfg.active && <Alert tone="warning">{T.inactive}</Alert>}
            </Card>
          </div>
        </div>
      )}
    </Async>
  );
}
