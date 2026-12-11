import { ErrorState, Loading } from '@goepay/ui';
import type { UseQueryResult } from '@tanstack/react-query';
import type { ReactNode } from 'react';

export interface AsyncProps<T> {
  query: UseQueryResult<T>;
  /** 加载中的占位，默认转圈 */
  loading?: ReactNode;
  children: (data: T) => ReactNode;
}

/** 单个查询的三态：加载中 / 失败（可重试）/ 成功后渲染 children。 */
export function Async<T>({ query, loading, children }: AsyncProps<T>) {
  if (query.data !== undefined) return <>{children(query.data)}</>;
  if (query.isError) return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  return <>{loading ?? <Loading />}</>;
}
