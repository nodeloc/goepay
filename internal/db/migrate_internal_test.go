package db

import (
	"reflect"
	"testing"
)

func TestSplitStatements(t *testing.T) {
	src := NoTxMarker + `
-- 注释里的分号; 不拆
CREATE INDEX CONCURRENTLY IF NOT EXISTS a_idx ON a (x) WHERE note <> 'x;y';
/* 块注释; */ SELECT $$ a; b $$, $tag$ c; $tag$;
SELECT "weird;name" FROM t;
-- 只有注释的结尾片段会被丢弃
`
	got := splitStatements(src)
	want := []string{
		NoTxMarker + "\n-- 注释里的分号; 不拆\nCREATE INDEX CONCURRENTLY IF NOT EXISTS a_idx ON a (x) WHERE note <> 'x;y'",
		"/* 块注释; */ SELECT $$ a; b $$, $tag$ c; $tag$",
		`SELECT "weird;name" FROM t`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("拆分结果不对：\n%q\n%q", got, want)
	}
	if !isNoTx("\n"+NoTxMarker+"\nSELECT 1;") || isNoTx("SELECT 1; "+NoTxMarker) {
		t.Fatal("无事务标记识别不对")
	}
	if got := trimLeadingComments("-- a\n /* b */\n  CREATE INDEX x"); got != "CREATE INDEX x" {
		t.Fatalf("去掉开头注释：%q", got)
	}
	m := createIndexConcurrently.FindStringSubmatch("create unique index concurrently if not exists o_idx on only orders (x)")
	if m == nil || m[2] != "o_idx" || m[3] != "orders" {
		t.Fatalf("CREATE INDEX CONCURRENTLY 解析不对：%q", m)
	}
}
