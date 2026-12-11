/**
 * @goepay/ui —— GoePay 控制台前端基座。
 * 样式入口另行引入：`import '@goepay/ui/styles.css'`（各应用 main.tsx 里一次）。
 */

// 基础
export { cx, type ClassValue } from './cx';
export { useTheme, setThemeMode, toggleTheme, THEME_STORAGE_KEY, type Theme, type ThemeMode, type ThemeState } from './theme';
export { M, zhCN, setMessages, type Messages } from './locale';
export { Icon, ICON_NAMES, type IconName, type IconProps } from './icons/Icon';
export { LogoMark, Wordmark, LogoFull, LogoAnimated, BRAND, type LogoMarkProps, type WordmarkProps, type LogoFullProps, type LogoAnimatedProps } from './logo/Logo';

// 按钮与表单
export { Button, ButtonLink, ButtonAnchor, IconButton, IconLink, type ButtonProps, type ButtonLinkProps, type ButtonAnchorProps, type IconButtonProps, type IconLinkProps, type ButtonVariant, type ButtonSize } from './components/Button';
export { FormField, useFieldControl, type FormFieldProps } from './components/Field';
export { Input, PasswordInput, SearchInput, Textarea, type InputProps, type PasswordInputProps, type SearchInputProps, type TextareaProps } from './components/Input';
export { Select, type SelectProps, type SelectOption } from './components/Select';
export { Checkbox, Radio, RadioGroup, Switch, Segmented, type CheckboxProps, type RadioProps, type RadioGroupProps, type RadioOption, type SwitchProps, type SegmentedProps, type SegmentedOption } from './components/Toggles';
export { FilterBar, DateRangePicker, type FilterBarProps, type DateRangePickerProps } from './components/Filter';

// 展示
export {
  Card,
  StatCard,
  StatGrid,
  Delta,
  Tag,
  StatusBadge,
  Chip,
  Kbd,
  Avatar,
  PayMethod,
  TwoLine,
  Money,
  TextLink,
  Alert,
  PageHeader,
  ProgressBar,
  Empty,
  Spinner,
  Loading,
  Skeleton,
  ErrorState,
  CopyButton,
  Copyable,
  Descriptions,
  type CardProps,
  type StatCardProps,
  type DeltaProps,
  type TagProps,
  type StatusBadgeProps,
  type AvatarProps,
  type PayMethodProps,
  type MoneyProps,
  type TextLinkProps,
  type AlertProps,
  type PageHeaderProps,
  type ProgressBarProps,
  type EmptyProps,
  type SpinnerProps,
  type SkeletonProps,
  type ErrorStateProps,
  type CopyButtonProps,
  type DescriptionsProps,
  type DescriptionItem,
} from './components/Display';
export { Table, TableTools, Pagination, type TableProps, type Column, type SortState, type TableSelection, type RowKey, type PaginationProps } from './components/Table';
export { Tabs, TabPanel, type TabsProps, type TabItem, type TabPanelProps } from './components/Tabs';

// 弹层
export { Modal, Drawer, ConfirmDialog, confirm, type ModalProps, type DrawerProps, type ConfirmDialogProps, type ConfirmOptions } from './components/Modal';
export { toast, Toaster, OverlayHost, type ToastTone } from './components/Toast';
export { Dropdown, RowActions, type DropdownProps, type DropdownTriggerProps, type MenuEntry, type RowActionsProps } from './components/Dropdown';
export { Popover, type PopoverProps } from './components/Popover';

// 图表
export { LineChart, type LineChartProps, type LineSeries } from './charts/LineChart';
export { BarChart, type BarChartProps, type BarSeries } from './charts/BarChart';
export { DonutChart, GaugeChart, Sparkline, type DonutChartProps, type DonutDatum, type GaugeChartProps, type SparklineProps } from './charts/Donut';
export { Legend, cssColor, niceScale, type ChartColor, type LegendItem } from './charts/common';

// 布局
export { AppShell, type AppShellProps } from './layout/AppShell';
export { AuthLayout, AuthHead, CenterPage, type AuthLayoutProps, type CenterPageProps } from './layout/AuthLayout';
export { findMenu, menuPaths, type MenuGroup, type MenuLeaf, type MenuMatch } from './layout/menu';
export { usePageMeta, type PageMeta } from './layout/pages';

// API / 会话 / 权限
export { createClient, ApiError, CODE_CSRF, errorMessage, toQuery, type ApiClient, type ClientOptions, type RequestOptions, type Paged, type QueryParams, type QueryValue } from './api/client';
export { createQueryClient, ApiProvider, useApi } from './api/query';
export { useList, type UseListOptions, type UseListResult, type ListFilters } from './api/useList';
export { SessionProvider, useSession, Can, sessionQueryKey, isTotpRequired, type SessionData, type SessionValue, type SessionStatus, type CanProps, type SessionProviderProps } from './auth/session';
export { AppProviders, type AppProvidersProps } from './AppProviders';

// 格式化
export { formatMoney, formatCount, formatRate, formatPercent, formatCompact, moneyToNumber, type MoneyOptions } from './format/money';
export { formatTime, formatDate, formatDay, formatClock, formatRelative, presetRange, rangeToRFC3339, type DateRange, type RangePreset, type TimeInput } from './format/time';
export { STATUS, PAY_TYPES, statusMeta, statusLabel, statusOptions, payTypeMeta, type StatusKind, type StatusMeta, type Tone } from './format/status';
export { maskPhone, maskEmail, maskSecret, maskAccount, maskName, ellipsisMiddle } from './format/mask';

// 二维码（前端生成）
export { QRCode, encodeQR, type QRCodeProps, type QRErrorLevel } from './components/QRCode';

// 进件（动态表单与只读展示，两个应用共用）
export * from './applyment';
