import { describe, expect, it } from 'vitest';
import { cleanAmount, compareAmount, isAmount, isZeroAmount } from './format';

describe('金额输入（商户中心）', () => {
  it('isAmount：正数、最多两位小数、整数部分至多 9 位', () => {
    expect(isAmount('0.01')).toBe(true);
    expect(isAmount('100')).toBe(true);
    expect(isAmount(' 12.5 ')).toBe(true);
    expect(isAmount('0')).toBe(false);
    expect(isAmount('0.00')).toBe(false);
    expect(isAmount('1.234')).toBe(false);
    expect(isAmount('-1')).toBe(false);
    expect(isAmount('1e3')).toBe(false);
    expect(isAmount('1234567890')).toBe(false);
    expect(isAmount('')).toBe(false);
  });

  it('cleanAmount：只保留数字和一个小数点，两位小数', () => {
    expect(cleanAmount('12a.3.45')).toBe('12.34');
    expect(cleanAmount('.5')).toBe('0.5');
    expect(cleanAmount('¥1,000')).toBe('1000');
    expect(cleanAmount('12345678901')).toBe('123456789');
    expect(cleanAmount('7.')).toBe('7.');
  });

  it('compareAmount：按分比较，不经过浮点', () => {
    expect(compareAmount('10.1', '10.10')).toBe(0);
    expect(compareAmount('10', '9.99')).toBe(1);
    expect(compareAmount('0.1', '0.3')).toBe(-1);
    expect(compareAmount('-1', '0')).toBe(-1);
    expect(compareAmount('99999999999999999.99', '99999999999999999.98')).toBe(1);
  });

  it('isZeroAmount', () => {
    expect(isZeroAmount('')).toBe(true);
    expect(isZeroAmount(null)).toBe(true);
    expect(isZeroAmount('0.00')).toBe(true);
    expect(isZeroAmount('0.01')).toBe(false);
  });
});
