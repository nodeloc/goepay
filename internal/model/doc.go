// Package model 定义与数据库 schema 一一对应的领域结构体、状态枚举、业务错误与管理员权限点。
//
// 约定：
//   - 结构体字段与 migrations/0001_init.sql 的列一一对应：`db` tag 是列名（store 层按它自动生成列清单与扫描），
//     `json` tag 同样是列名，控制台 API 可直接序列化；
//   - 金额字段用 money.Amount（JSON 为元字符串 "12.30"），费率用 money.BP（JSON 为百分比字符串 "98.50"）；
//   - 可空列用指针；DATE 列用 model.Date（JSON 为 "2006-01-02"）；
//   - 密文/敏感列（api_key、password_hash、totp_secret、config、appsecret）的 json tag 一律为 "-"，
//     永远不会被直接序列化出去；需要展示时由 handler 显式构造视图对象（通常是掩码）；
//   - 状态常量为无类型整数常量，可直接与 int16 字段比较/赋值。
package model
