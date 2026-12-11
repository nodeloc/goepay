// Package migrations 内嵌全部 SQL 迁移文件，由 internal/db 的迁移执行器按文件名顺序执行。
//
// 约定：文件名 NNNN_说明.sql（如 0001_init.sql），按字典序执行；已发布的迁移不得修改，只能新增。
package migrations

import "embed"

// FS 包含本目录下全部 .sql 文件。
//
//go:embed *.sql
var FS embed.FS
