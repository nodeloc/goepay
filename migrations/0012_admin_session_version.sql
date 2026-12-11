-- 管理员会话版本号：会话里记下登录时的版本，每次请求与库里的当前值比对，不一致即视为会话已失效。
-- 修改权限 / 超管身份 / 启停状态时由触发器自动加一（不依赖调用方记得吊销会话；CLI、SQL 直改同样生效）；
-- 改密、重置二次验证由应用代码显式加一。删除管理员后查不到记录，会话同样立即失效。
-- 默认值为 0：升级前签发的会话（没有版本号，按 0 处理）在没有发生上述变更前继续有效。
ALTER TABLE admin_users ADD COLUMN session_version BIGINT NOT NULL DEFAULT 0;

CREATE FUNCTION admin_users_bump_session_version() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.is_super IS DISTINCT FROM OLD.is_super
        OR NEW.status IS DISTINCT FROM OLD.status
        -- 超管的权限列表不起作用：只有普通管理员的权限变化才需要让会话失效
        OR (NOT NEW.is_super AND NEW.permissions IS DISTINCT FROM OLD.permissions) THEN
        NEW.session_version := OLD.session_version + 1;
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER admin_users_session_version BEFORE UPDATE ON admin_users
    FOR EACH ROW EXECUTE FUNCTION admin_users_bump_session_version();
