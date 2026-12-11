import { ButtonLink, CenterPage, usePageMeta } from '@goepay/ui';

const T = {
  title: '页面不存在',
  desc: '你访问的地址不存在，或者已被移除。请检查地址，或从左侧菜单进入。',
  back: '返回首页',
};

export default function NotFound() {
  usePageMeta({ title: T.title, crumbs: [T.title] });
  return (
    <CenterPage code="404" title={T.title} description={T.desc}>
      <ButtonLink to="/" variant="primary">
        {T.back}
      </ButtonLink>
    </CenterPage>
  );
}
