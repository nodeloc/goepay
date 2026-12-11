import { Card, Descriptions, formatMoney } from '@goepay/ui';
import { Async } from '../../components/Async';
import { PayOrderForm } from '../../components/PayOrderForm';
import { compareAmount, isZeroAmount } from '../../lib/format';
import { useGet } from '../../lib/query';
import type { ToolsConfig } from '../../types';

const T = {
  title: '余额充值',
  sub: '在线支付为商户余额充值，支付成功后余额才会增加',
  submit: '去支付',
  closed: '平台暂未开放余额充值。',
  inactive: '账号当前不是正常状态（待审核或已停用），暂时不能充值。',
  info: '充值说明',
  balance: '当前余额',
  min: '单笔最低',
  max: '单笔最高',
  noMax: '不限',
  notes: ['充值的余额可用于代付转账、退款扣款等。', '充值订单同样会出现在订单管理里，类型为「余额充值」。'],
};

const PRESETS = ['10.00', '50.00', '100.00', '500.00', '1000.00'];

/** 余额充值（GET /tools/config、POST /tools/recharge）。 */
export default function Recharge() {
  const q = useGet<ToolsConfig>('/tools/config');
  return (
    <Async query={q}>
      {(cfg) => {
        const within = (p: string) => compareAmount(p, cfg.recharge_min_amount) >= 0 && (isZeroAmount(cfg.recharge_max_amount) || compareAmount(p, cfg.recharge_max_amount) <= 0);
        return (
          <div className="mc-cols">
            <div className="mc-col-main">
              <PayOrderForm
                endpoint="/tools/recharge"
                title={T.title}
                sub={T.sub}
                submitText={T.submit}
                min={cfg.recharge_min_amount}
                max={cfg.recharge_max_amount}
                presets={PRESETS.filter(within)}
                payTypes={cfg.pay_types}
                disabledReason={!cfg.active ? T.inactive : !cfg.recharge_open ? T.closed : null}
              />
            </div>
            <div className="mc-col-side">
              <Card title={T.info}>
                <Descriptions
                  alignRight
                  items={[
                    { label: T.balance, value: formatMoney(cfg.balance) },
                    { label: T.min, value: formatMoney(cfg.recharge_min_amount) },
                    { label: T.max, value: isZeroAmount(cfg.recharge_max_amount) ? T.noMax : formatMoney(cfg.recharge_max_amount) },
                  ]}
                />
                <ul className="mc-ol">
                  {T.notes.map((n) => (
                    <li key={n}>{n}</li>
                  ))}
                </ul>
              </Card>
            </div>
          </div>
        );
      }}
    </Async>
  );
}
