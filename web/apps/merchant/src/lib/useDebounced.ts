import { useEffect, useState } from 'react';

/** 值稳定 `delay` 毫秒后才更新（金额试算等输入联动的请求用）。 */
export function useDebounced<T>(value: T, delay = 350): T {
  const [v, setV] = useState(value);
  useEffect(() => {
    const t = window.setTimeout(() => setV(value), delay);
    return () => window.clearTimeout(t);
  }, [value, delay]);
  return v;
}
