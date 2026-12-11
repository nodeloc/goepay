package importer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// identRe 限制表前缀、表名、排序列只能是字母数字下划线：它们会被拼进 SQL。
var identRe = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// MySQLSource 从易支付的 MySQL / MariaDB 读取数据。
//
// 全部读取在同一个只读、可重复读事务内完成：导入期间源站仍有写入时，各表之间看到的是同一时刻的快照。
// 所有列按文本读出（不让驱动解析时间），时间的时区由映射层统一按 Asia/Shanghai 解释。
type MySQLSource struct {
	db     *sql.DB
	conn   *sql.Conn
	tx     *sql.Tx
	prefix string
	schema string
}

// OpenMySQL 连接源库。dsn 形如 user:pass@tcp(127.0.0.1:3306)/epay；prefix 是表前缀（默认 pay_）。
func OpenMySQL(ctx context.Context, dsn, prefix string) (*MySQLSource, error) {
	if prefix == "" {
		prefix = "pay_"
	}
	if !identRe.MatchString(prefix) {
		return nil, errors.New("表前缀只能包含字母、数字与下划线")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		// 不回显 dsn：里面有口令
		return nil, errors.New("源库连接串格式不正确，应形如 user:pass@tcp(127.0.0.1:3306)/dbname")
	}
	if cfg.DBName == "" {
		return nil, errors.New("源库连接串缺少数据库名")
	}
	cfg.ParseTime = false // 时间按文本读取，由映射层按业务时区解析
	cfg.InterpolateParams = false
	if cfg.Timeout == 0 {
		cfg.Timeout = 10 * time.Second
	}
	if !strings.Contains(dsn, "charset=") {
		// 连接串没有指定字符集时用 utf8mb4：源表即使是 utf8 / utf8mb3，中文也能正确读出
		if err := cfg.Apply(mysql.Charset("utf8mb4", "")); err != nil {
			return nil, errors.New("源库连接参数无效")
		}
	}
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, errors.New("源库连接参数无效")
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(2)

	s := &MySQLSource{db: db, prefix: prefix, schema: cfg.DBName}
	if s.conn, err = db.Conn(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("无法连接源库：%w", scrubMySQLError(err))
	}
	if s.tx, err = s.conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}); err != nil {
		s.Close()
		return nil, fmt.Errorf("源库开启只读事务失败：%w", scrubMySQLError(err))
	}
	return s, nil
}

// scrubMySQLError 去掉驱动错误里可能带出的连接信息，只保留服务端的错误码与消息。
func scrubMySQLError(err error) error {
	var me *mysql.MySQLError
	if errors.As(err, &me) {
		return fmt.Errorf("MySQL 错误 %d：%s", me.Number, me.Message)
	}
	return err
}

func (s *MySQLSource) tableName(table string) (string, error) {
	if !identRe.MatchString(table) {
		return "", fmt.Errorf("非法的表名 %q", table)
	}
	return "`" + s.prefix + table + "`", nil
}

// HasTable 实现 Source。
func (s *MySQLSource) HasTable(ctx context.Context, table string) (bool, error) {
	if !identRe.MatchString(table) {
		return false, fmt.Errorf("非法的表名 %q", table)
	}
	var n int
	err := s.tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = ? AND table_name = ?`,
		s.schema, s.prefix+table).Scan(&n)
	if err != nil {
		return false, scrubMySQLError(err)
	}
	return n > 0, nil
}

// Each 实现 Source。
func (s *MySQLSource) Each(ctx context.Context, table, orderBy string, fn func(Row) error) error {
	name, err := s.tableName(table)
	if err != nil {
		return err
	}
	q := "SELECT * FROM " + name
	if cols := splitCSV(orderBy); len(cols) > 0 {
		for i, c := range cols {
			if !identRe.MatchString(c) {
				return fmt.Errorf("非法的排序列 %q", c)
			}
			cols[i] = "`" + c + "`"
		}
		q += " ORDER BY " + strings.Join(cols, ", ")
	}
	rows, err := s.tx.QueryContext(ctx, q)
	if err != nil {
		return fmt.Errorf("读取源表 %s 失败：%w", s.prefix+table, scrubMySQLError(err))
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	raw := make([]sql.RawBytes, len(cols))
	dest := make([]any, len(cols))
	for i := range raw {
		dest[i] = &raw[i]
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return fmt.Errorf("读取源表 %s 失败：%w", s.prefix+table, scrubMySQLError(err))
		}
		r := make(Row, len(cols))
		for i, c := range cols {
			if raw[i] == nil {
				r[c] = nil
				continue
			}
			v := string(raw[i])
			r[c] = &v
		}
		if err := fn(r); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("读取源表 %s 失败：%w", s.prefix+table, scrubMySQLError(err))
	}
	return nil
}

// Tables 实现 Source。
func (s *MySQLSource) Tables(ctx context.Context) (map[string]int64, error) {
	rows, err := s.tx.QueryContext(ctx,
		`SELECT table_name FROM information_schema.tables WHERE table_schema = ? AND table_type = 'BASE TABLE'`, s.schema)
	if err != nil {
		return nil, scrubMySQLError(err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		if strings.HasPrefix(n, s.prefix) && identRe.MatchString(n) {
			names = append(names, n)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, scrubMySQLError(err)
	}
	out := make(map[string]int64, len(names))
	for _, n := range names {
		var c int64
		if err := s.tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM `"+n+"`").Scan(&c); err != nil {
			return nil, scrubMySQLError(err)
		}
		out[strings.TrimPrefix(n, s.prefix)] = c
	}
	return out, nil
}

// Close 结束只读事务并断开连接。
func (s *MySQLSource) Close() error {
	if s.tx != nil {
		_ = s.tx.Rollback()
		s.tx = nil
	}
	if s.conn != nil {
		_ = s.conn.Close()
		s.conn = nil
	}
	return s.db.Close()
}
