import { describe, expect, it } from 'vitest';
import { formatCompact, formatCount, formatMoney, formatPercent, formatRate, moneyToNumber } from './money';

describe('formatMoney', () => {
  it('千分位与两位小数', () => {
    expect(formatMoney('12846')).toBe('¥12,846.00');
    expect(formatMoney('1234567.8')).toBe('¥1,234,567.80');
    expect(formatMoney('0.01')).toBe('¥0.01');
    expect(formatMoney('999')).toBe('¥999.00');
  });

  it('负数把符号放在货币符号前', () => {
    expect(formatMoney('-5.97')).toBe('-¥5.97');
    expect(formatMoney('-1234.5')).toBe('-¥1,234.50');
  });

  it('零不带正负号', () => {
    expect(formatMoney('-0.00')).toBe('¥0.00');
    expect(formatMoney('0', { sign: true })).toBe('¥0.00');
  });

  it('sign 选项给正数加 +', () => {
    expect(formatMoney('5', { sign: true })).toBe('+¥5.00');
    expect(formatMoney('-5', { sign: true })).toBe('-¥5.00');
  });

  it('自定义货币符号、小数位与空值占位', () => {
    expect(formatMoney('1000000', { symbol: '' })).toBe('1,000,000.00');
    expect(formatMoney('12.5', { symbol: '$' })).toBe('$12.50');
    expect(formatMoney('12.99', { digits: 0 })).toBe('¥12');
    expect(formatMoney('1.5', { digits: 4 })).toBe('¥1.5000');
    expect(formatMoney('', { empty: '—' })).toBe('—');
  });

  it('空值与非法输入返回占位', () => {
    expect(formatMoney(null)).toBe('-');
    expect(formatMoney(undefined)).toBe('-');
    expect(formatMoney('')).toBe('-');
    expect(formatMoney('abc')).toBe('-');
    expect(formatMoney('1.2.3')).toBe('-');
    expect(formatMoney('1e5')).toBe('-');
    expect(formatMoney(Number.NaN)).toBe('-');
    expect(formatMoney(Number.POSITIVE_INFINITY)).toBe('-');
  });

  it('容忍空白、已有的千分位与前导零', () => {
    expect(formatMoney(' 12.3 ')).toBe('¥12.30');
    expect(formatMoney('1,234.5')).toBe('¥1,234.50');
    expect(formatMoney('007.5')).toBe('¥7.50');
    expect(formatMoney('+3')).toBe('¥3.00');
  });

  it('字符串层面处理，不经过浮点：超大金额不丢精度，多余小数截断而不是四舍五入', () => {
    expect(formatMoney('12345678901234567890.12')).toBe('¥12,345,678,901,234,567,890.12');
    expect(formatMoney('12.345')).toBe('¥12.34');
    expect(formatMoney('0.999')).toBe('¥0.99');
  });

  it('数字输入按 toFixed 取位', () => {
    expect(formatMoney(0.1 + 0.2)).toBe('¥0.30');
    expect(formatMoney(1234)).toBe('¥1,234.00');
    expect(formatMoney(-2.5)).toBe('-¥2.50');
  });
});

describe('formatCount', () => {
  it('整数千分位', () => {
    expect(formatCount(18402)).toBe('18,402');
    expect(formatCount('-1234567')).toBe('-1,234,567');
    expect(formatCount(0)).toBe('0');
    expect(formatCount(999)).toBe('999');
  });

  it('非整数原样返回，空值返回占位', () => {
    expect(formatCount('12.5')).toBe('12.5');
    expect(formatCount(null)).toBe('-');
    expect(formatCount('', '—')).toBe('—');
  });
});

describe('formatRate', () => {
  it('去掉多余的 0 并加 %', () => {
    expect(formatRate('98.50')).toBe('98.5%');
    expect(formatRate('100.00')).toBe('100%');
    expect(formatRate('0.60')).toBe('0.6%');
    expect(formatRate('5')).toBe('5%');
    expect(formatRate(2.35)).toBe('2.35%');
  });

  it('非法输入返回占位', () => {
    expect(formatRate('abc')).toBe('-');
    expect(formatRate(undefined)).toBe('-');
  });
});

describe('formatPercent', () => {
  it('比例转百分比', () => {
    expect(formatPercent(0.913)).toBe('91.3%');
    expect(formatPercent(0.5, 0)).toBe('50%');
    expect(formatPercent(1)).toBe('100.0%');
  });

  it('非有限数返回占位', () => {
    expect(formatPercent(Number.NaN)).toBe('-');
    expect(formatPercent(null)).toBe('-');
  });
});

describe('formatCompact', () => {
  it('万 / 亿 单位', () => {
    expect(formatCompact(16000)).toBe('1.6万');
    expect(formatCompact(10000)).toBe('1万');
    expect(formatCompact(123456789)).toBe('1.23亿');
    expect(formatCompact(-25000)).toBe('-2.5万');
  });

  it('一万以下保留千分位与至多两位小数', () => {
    expect(formatCompact(8000)).toBe('8,000');
    expect(formatCompact(1234.567)).toBe('1,234.57');
    expect(formatCompact(0)).toBe('0');
    expect(formatCompact(-999)).toBe('-999');
  });
});

describe('moneyToNumber', () => {
  it('元字符串转 number（仅供图表）', () => {
    expect(moneyToNumber('1,234.50')).toBe(1234.5);
    expect(moneyToNumber('-3')).toBe(-3);
    expect(moneyToNumber(7.25)).toBe(7.25);
  });

  it('空值与非法输入返回 0', () => {
    expect(moneyToNumber(null)).toBe(0);
    expect(moneyToNumber('')).toBe(0);
    expect(moneyToNumber('abc')).toBe(0);
    expect(moneyToNumber(Number.NaN)).toBe(0);
  });
});
