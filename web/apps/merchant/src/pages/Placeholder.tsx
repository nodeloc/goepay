import { ButtonLink, CenterPage, Icon } from '@goepay/ui';

const T = {
  desc: '该页面已在菜单中登记，功能正在建设中。',
  back: '返回首页',
};

/** 菜单已登记、页面尚未实现时的占位页（routes.tsx 自动生成）。 */
export default function Placeholder({ title }: { title: string }) {
  return (
    <CenterPage code={<Icon name="tool" size={48} />} title={title} description={T.desc}>
      <ButtonLink to="/">{T.back}</ButtonLink>
    </CenterPage>
  );
}
