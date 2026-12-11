import type { ReactNode } from 'react';
import { IconButton } from '../components/Button';
import { Icon } from '../icons/Icon';
import { M } from '../locale';
import { LogoAnimated } from '../logo/Logo';
import { useTheme } from '../theme';

export interface AuthLayoutProps {
  /** 左侧品牌面板的大标题；传数组可指定断行位置（每项一行，屏幕窄时仍会自动折行） */
  headline: string | string[];
  /** 大标题下的说明 */
  description?: string;
  /** 带对勾的卖点列表 */
  features?: string[];
  /** 左下角页脚（版权等） */
  footer?: ReactNode;
  /** 右侧表单区内容（通常是 `<form className="gp-auth-form">`） */
  children: ReactNode;
}

/**
 * 登录 / 注册 / 找回密码页的两栏布局（design/admin/Login.dc.html）：
 * 左侧 Night 品牌面板（动效 Logo + 标语），右侧表单；窄屏时品牌面板收成顶部条。
 */
export function AuthLayout({ headline, description, features, footer, children }: AuthLayoutProps) {
  const theme = useTheme();
  return (
    <div className="gp-auth">
      <section className="gp-auth-brand" aria-label="GoePay">
        <LogoAnimated theme="dark" size={40} />
        <div className="gp-auth-pitch">
          <h1>{typeof headline === 'string' ? headline : headline.map((line) => <span key={line}>{line}</span>)}</h1>
          {description && <p>{description}</p>}
          {features && features.length > 0 && (
            <ul>
              {features.map((f) => (
                <li key={f}>
                  <Icon name="check" />
                  {f}
                </li>
              ))}
            </ul>
          )}
        </div>
        <span className="gp-auth-foot">{footer}</span>
      </section>
      <main className="gp-auth-main">
        <div className="gp-auth-tools">
          <IconButton icon={theme.theme === 'dark' ? 'sun' : 'moon'} variant="ghost" label={theme.theme === 'dark' ? M.shell.toLight : M.shell.toDark} onClick={theme.toggle} />
        </div>
        {children}
      </main>
    </div>
  );
}

/** 表单区标题块。 */
export function AuthHead({ title, sub }: { title: string; sub?: ReactNode }) {
  return (
    <div className="gp-auth-head">
      <h2>{title}</h2>
      {sub != null && <p>{sub}</p>}
    </div>
  );
}

export interface CenterPageProps {
  /** 大号状态码或图形 */
  code?: ReactNode;
  title: string;
  description?: ReactNode;
  /** 操作按钮 */
  children?: ReactNode;
}

/** 居中的整页状态（404、无权限、占位页）。 */
export function CenterPage({ code, title, description, children }: CenterPageProps) {
  return (
    <div className="gp-center-page">
      {code != null && <div className="gp-center-code">{code}</div>}
      <h1>{title}</h1>
      {description != null && <p>{description}</p>}
      {children}
    </div>
  );
}
