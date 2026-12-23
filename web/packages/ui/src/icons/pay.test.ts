import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';
import { PAY_ICONS, payIcon } from './pay';

const read = (p: string) => readFileSync(new URL(p, import.meta.url), 'utf8');

describe('支付方式图标', () => {
  it('按调用值取图标，币种.网络 按币种', () => {
    expect(payIcon('alipay')).toBe(PAY_ICONS.alipay);
    expect(payIcon('usdt.trc20')).toBe(PAY_ICONS.usdt);
  });
  it('未知调用值没有图标', () => {
    for (const n of ['custom', 'usdc.polygon', '../x.usdt', 'constructor', '', null, undefined]) expect(payIcon(n)).toBeUndefined();
  });
  it('与收银台的图标文件一致', () => {
    for (const n of Object.keys(PAY_ICONS).filter((k) => k !== 'wechat')) {
      expect(read(`./pay/${n}.svg`), n).toBe(read(`../../../../../internal/api/paypage/static/icons/${n}.svg`));
    }
  });
});
