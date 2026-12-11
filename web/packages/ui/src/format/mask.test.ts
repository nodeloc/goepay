import { describe, expect, it } from 'vitest';
import { ellipsisMiddle, maskAccount, maskEmail, maskName, maskPhone, maskSecret } from './mask';

describe('脱敏', () => {
  it('maskPhone', () => {
    expect(maskPhone('13812342046')).toBe('138****2046');
    expect(maskPhone('12345')).toBe('1***5');
    expect(maskPhone('12')).toBe('12');
    expect(maskPhone('')).toBe('-');
  });

  it('maskEmail', () => {
    expect(maskEmail('zhaokai@example.com')).toBe('zha***@example.com');
    expect(maskEmail('ab@example.com')).toBe('a***@example.com');
    expect(maskEmail('not-an-email')).toBe('not-an-email');
    expect(maskEmail(null)).toBe('-');
  });

  it('maskSecret 保留首尾 4 位，中间最多 16 个 •', () => {
    expect(maskSecret('a8f2000000000000000000003c91')).toBe(`a8f2${'•'.repeat(16)}3c91`);
    expect(maskSecret('a8f2xx3c91')).toBe('a8f2••3c91');
    expect(maskSecret('short')).toBe('•••••');
  });

  it('maskAccount 只保留后 4 位，邮箱按邮箱脱敏', () => {
    expect(maskAccount('6222 0000 1234 6612')).toBe('**** 6612');
    expect(maskAccount('payee@example.com')).toBe('pay***@example.com');
    expect(maskAccount('1234')).toBe('1234');
  });

  it('maskName 按字符（而不是 UTF-16 单元）处理', () => {
    expect(maskName('陈立')).toBe('陈*');
    expect(maskName('欧阳娜娜')).toBe('欧**娜');
    expect(maskName('王')).toBe('王');
  });

  it('ellipsisMiddle', () => {
    expect(ellipsisMiddle('o7Lq3tAbCdEfGhX2wQ')).toBe('o7Lq3t…X2wQ');
    expect(ellipsisMiddle('short')).toBe('short');
    expect(ellipsisMiddle(undefined)).toBe('-');
  });
});
