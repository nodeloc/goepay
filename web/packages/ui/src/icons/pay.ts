import alipay from './pay/alipay.svg';
import bank from './pay/bank.svg';
import douyinpay from './pay/douyinpay.svg';
import jdpay from './pay/jdpay.svg';
import paypal from './pay/paypal.svg';
import qqpay from './pay/qqpay.svg';
import stripe from './pay/stripe.svg';
import usdt from './pay/usdt.svg';
import wechat from './pay/wechat.svg';
import wxpay from './pay/wxpay.svg';

/**
 * 支付方式的品牌图标（pay_types.name → 图片地址）。
 * 除 wechat（微信快捷登录用）外，与收银台 internal/api/paypage/static/icons 下的同名文件保持一致（pay.test.ts 校验）。
 */
export const PAY_ICONS: Readonly<Record<string, string>> = { alipay, bank, douyinpay, jdpay, paypal, qqpay, stripe, usdt, wechat, wxpay };

/** 「币种.网络」形式的调用值（如 usdt.trc20）按币种取图标；没有内置图标时返回 undefined。 */
export function payIcon(name: string | null | undefined): string | undefined {
  if (!name) return undefined;
  for (const key of [name, name.split('.')[0] ?? '']) if (Object.hasOwn(PAY_ICONS, key)) return PAY_ICONS[key];
  return undefined;
}
