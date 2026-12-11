import type { AnchorHTMLAttributes, ButtonHTMLAttributes, ReactNode, Ref } from 'react';
import { Link, type LinkProps } from 'react-router';
import { cx } from '../cx';
import { Icon, type IconName } from '../icons/Icon';

export type ButtonVariant = 'default' | 'primary' | 'success' | 'danger' | 'soft' | 'text';
export type ButtonSize = 'sm' | 'md' | 'lg';

interface ButtonStyleProps {
  /** 默认描边按钮；primary 主操作；success 导出类；danger 破坏性；soft 弱强调；text 文字按钮 */
  variant?: ButtonVariant;
  size?: ButtonSize;
  /** 撑满容器宽度 */
  block?: boolean;
  /** 左侧图标 */
  icon?: IconName;
  /** 右侧图标（如下拉箭头） */
  iconRight?: IconName;
}

function btnClass({ variant = 'default', size = 'md', block }: ButtonStyleProps, loading?: boolean, className?: string) {
  return cx(
    'pa-btn',
    variant !== 'default' && `pa-btn--${variant}`,
    size !== 'md' && `pa-btn--${size}`,
    block && 'pa-btn--block',
    loading && 'pa-btn--loading',
    className,
  );
}

function content(icon: IconName | undefined, iconRight: IconName | undefined, loading: boolean | undefined, children: ReactNode) {
  return (
    <>
      {icon && !loading && <Icon name={icon} />}
      {children}
      {iconRight && <Icon name={iconRight} />}
    </>
  );
}

export interface ButtonProps extends ButtonStyleProps, ButtonHTMLAttributes<HTMLButtonElement> {
  /** 加载中：显示转圈并禁止点击（aria-busy） */
  loading?: boolean;
  ref?: Ref<HTMLButtonElement>;
}

/** 按钮。默认 `type="button"`，表单提交请显式传 `type="submit"`。 */
export function Button({ variant, size, block, icon, iconRight, loading, className, children, type = 'button', disabled, ...rest }: ButtonProps) {
  return (
    <button
      type={type}
      className={btnClass({ variant, size, block }, loading, className)}
      disabled={disabled}
      aria-busy={loading || undefined}
      {...rest}
      onClick={loading ? undefined : rest.onClick}
    >
      {content(icon, iconRight, loading, children)}
    </button>
  );
}

export interface ButtonLinkProps extends ButtonStyleProps, Omit<LinkProps, 'className'> {
  className?: string;
}

/** 外观是按钮的站内链接（react-router `Link`）。 */
export function ButtonLink({ variant, size, block, icon, iconRight, className, children, ...rest }: ButtonLinkProps) {
  return (
    <Link className={btnClass({ variant, size, block }, false, className)} {...rest}>
      {content(icon, iconRight, false, children)}
    </Link>
  );
}

export interface ButtonAnchorProps extends ButtonStyleProps, AnchorHTMLAttributes<HTMLAnchorElement> {}

/** 外观是按钮的普通 `<a>`（外链、下载）。 */
export function ButtonAnchor({ variant, size, block, icon, iconRight, className, children, ...rest }: ButtonAnchorProps) {
  return (
    <a className={btnClass({ variant, size, block }, false, className)} {...rest}>
      {content(icon, iconRight, false, children)}
    </a>
  );
}

interface IconBtnStyle {
  icon: IconName;
  /** 必填：无障碍名称，同时作为悬停提示 */
  label: string;
  /** default 带边框；ghost 无边框（顶栏、卡片工具）；more 表格行「更多」 */
  variant?: 'default' | 'ghost' | 'more';
  size?: 'sm' | 'md';
}

function iconBtnClass({ variant = 'default', size = 'md' }: Pick<IconBtnStyle, 'variant' | 'size'>, className?: string) {
  return cx('pa-icon-btn', variant !== 'default' && `pa-icon-btn--${variant}`, size === 'sm' && 'pa-icon-btn--sm', className);
}

export interface IconButtonProps extends IconBtnStyle, Omit<ButtonHTMLAttributes<HTMLButtonElement>, 'aria-label'> {
  ref?: Ref<HTMLButtonElement>;
}

/** 只有图标的按钮；`label` 必填。 */
export function IconButton({ icon, label, variant, size, className, type = 'button', title, ...rest }: IconButtonProps) {
  return (
    <button type={type} className={iconBtnClass({ variant, size }, className)} aria-label={label} title={title ?? label} {...rest}>
      <Icon name={icon} />
    </button>
  );
}

export interface IconLinkProps extends IconBtnStyle, Omit<LinkProps, 'className' | 'aria-label'> {
  className?: string;
}

/** 只有图标的站内链接（如详情页「返回列表」）。 */
export function IconLink({ icon, label, variant, size, className, title, ...rest }: IconLinkProps) {
  return (
    <Link className={iconBtnClass({ variant, size }, className)} aria-label={label} title={title ?? label} {...rest}>
      <Icon name={icon} />
    </Link>
  );
}
