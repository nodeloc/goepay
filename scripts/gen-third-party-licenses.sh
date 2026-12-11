#!/usr/bin/env bash
# 生成 THIRD_PARTY_LICENSES.md：GoePay 二进制 / 镜像中分发的第三方组件及其许可证。
#
#   scripts/gen-third-party-licenses.sh            # 重新生成仓库根目录的 THIRD_PARTY_LICENSES.md
#   scripts/gen-third-party-licenses.sh --check    # 只检查已提交的文件是否最新（不一致时退出码 1）
#
# 范围：
#   - Go：实际链接进 ./cmd/goepay 的模块（go list -deps，不含只在测试中使用的模块）与 Go 标准库；
#     许可证文本取自模块缓存（go env GOMODCACHE）中各模块根目录的 LICENSE 文件。
#   - 前端：web/ 中打包进管理后台与商户中心的运行时依赖（pnpm licenses list --prod，
#     排除只提供类型声明、不进入打包产物的包）。需要先在 web/ 下执行 pnpm install。
#
# 输出不含时间戳，相同的依赖得到相同的文件。新增或升级依赖后请重新运行并提交结果（make licenses）。
set -euo pipefail
export LC_ALL=C

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="$ROOT/THIRD_PARTY_LICENSES.md"
CHECK=0
[[ "${1:-}" == "--check" ]] && CHECK=1

command -v go >/dev/null || { echo "需要 go" >&2; exit 1; }
command -v node >/dev/null || { echo "需要 node" >&2; exit 1; }
command -v pnpm >/dev/null || { echo "需要 pnpm" >&2; exit 1; }
[[ -d "$ROOT/web/node_modules" ]] || { echo "web/node_modules 不存在：请先执行 pnpm -C web install --frozen-lockfile" >&2; exit 1; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# classify <许可证文件> → SPDX 标识；无法识别时输出 UNKNOWN
classify() {
	local f="$1"
	if grep -q "Mozilla Public License" "$f" && grep -q "Version 2.0" "$f"; then echo "MPL-2.0"
	elif grep -q "Apache License" "$f" && grep -q "Version 2.0" "$f"; then echo "Apache-2.0"
	elif grep -q "Permission is hereby granted, free of charge" "$f"; then echo "MIT"
	elif grep -q "Redistribution and use in source and binary forms" "$f"; then
		if grep -qiE "Neither the name|names of its contributors|name of the copyright holder" "$f"; then echo "BSD-3-Clause"; else echo "BSD-2-Clause"; fi
	elif grep -q "Permission to use, copy, modify, and/or distribute this software" "$f"; then echo "ISC"
	else echo "UNKNOWN"
	fi
}

# license_files <目录> → 该目录下的许可证文件（按文件名排序）
license_files() {
	find "$1" -maxdepth 1 -type f \( -iname 'LICENSE*' -o -iname 'LICENCE*' -o -iname 'COPYING*' \) | sort
}

unknown=0

# ---------------------------------------------------------------- Go
cd "$ROOT"
GOVER="$(awk '$1 == "toolchain" { sub(/^go/, "", $2); print $2 }' go.mod)"
[[ -n "$GOVER" ]] || GOVER="$(awk '$1 == "go" { print $2 }' go.mod)"

go list -deps -f '{{if not .Standard}}{{with .Module}}{{if not .Main}}{{if .Replace}}{{.Replace.Path}} {{.Replace.Version}} {{.Replace.Dir}}{{else}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}{{end}}{{end}}' ./cmd/goepay \
	| sort -u > "$TMP/gomods"

: > "$TMP/go_rows"
: > "$TMP/go_texts"
: > "$TMP/mpl"
while read -r path version dir; do
	[[ -n "$path" ]] || continue
	files="$(license_files "$dir")"
	if [[ -z "$files" ]]; then
		echo "未找到许可证文件：$path@$version（$dir）" >&2
		unknown=1
		continue
	fi
	ids=""
	{
		echo
		echo "### $path $version"
		echo
	} >> "$TMP/go_texts"
	while read -r f; do
		id="$(classify "$f")"
		[[ "$id" == "UNKNOWN" ]] && { echo "无法识别许可证：$path@$version $(basename "$f")" >&2; unknown=1; }
		[[ " $ids " == *" $id "* ]] || ids="${ids:+$ids }$id"
		{
			echo "$(basename "$f")："
			echo
			echo '```text'
			cat "$f"
			echo '```'
		} >> "$TMP/go_texts"
	done <<< "$files"
	ids="${ids// / AND }"
	echo "| \`$path\` | $version | $ids | <https://pkg.go.dev/$path@$version> |" >> "$TMP/go_rows"
	[[ "$ids" == *MPL-2.0* ]] && echo "$path $version" >> "$TMP/mpl"
done < "$TMP/gomods"

GOROOT_LICENSE="$(go env GOROOT)/LICENSE"
[[ -f "$GOROOT_LICENSE" ]] || { echo "找不到 Go 标准库的 LICENSE：$GOROOT_LICENSE" >&2; exit 1; }

# ---------------------------------------------------------------- 前端
pnpm -C "$ROOT/web" licenses list --prod --json -r > "$TMP/web.json"
node --input-type=module - "$TMP/web.json" "$TMP" <<'EOF'
import fs from 'node:fs';
import path from 'node:path';

const [jsonFile, outDir] = process.argv.slice(2);
const byLicense = JSON.parse(fs.readFileSync(jsonFile, 'utf8'));
const pkgs = [];
for (const [license, list] of Object.entries(byLicense)) {
  for (const p of list) {
    p.versions.forEach((version, i) => {
      const dir = p.paths[i] ?? p.paths[0];
      const manifest = JSON.parse(fs.readFileSync(path.join(dir, 'package.json'), 'utf8'));
      // 只有类型声明（@types/*、csstype 等）的包不会进入打包产物
      const typesOnly = p.name.startsWith('@types/') ||
        (!manifest.main && !manifest.module && !manifest.exports && !manifest.browser && (manifest.types || manifest.typings));
      if (typesOnly) return;
      const files = fs.readdirSync(dir).filter((f) => /^(licen[cs]e|copying)/i.test(f)).sort();
      pkgs.push({ name: p.name, version, license, homepage: p.homepage, dir, files });
    });
  }
}
pkgs.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : a.version < b.version ? -1 : 1));
let rows = '';
let texts = '';
let missing = 0;
for (const p of pkgs) {
  const url = `https://www.npmjs.com/package/${p.name}/v/${p.version}`;
  rows += `| \`${p.name}\` | ${p.version} | ${p.license} | <${url}> |\n`;
  texts += `\n### ${p.name} ${p.version}\n\n`;
  if (p.files.length === 0) {
    console.error(`未找到许可证文件：${p.name}@${p.version}`);
    missing = 1;
    continue;
  }
  for (const f of p.files) {
    let body = fs.readFileSync(path.join(p.dir, f), 'utf8');
    if (!body.endsWith('\n')) body += '\n';
    texts += `${f}：\n\n\`\`\`text\n${body}\`\`\`\n`;
  }
}
fs.writeFileSync(path.join(outDir, 'web_rows'), rows);
fs.writeFileSync(path.join(outDir, 'web_texts'), texts);
process.exit(missing);
EOF

if [[ "$unknown" != 0 ]]; then
	echo "存在无法识别的许可证，请人工确认后再生成" >&2
	exit 1
fi

# ---------------------------------------------------------------- 输出
{
	cat <<EOF
# 第三方组件许可证 / Third-party licenses

> 本文件由 \`scripts/gen-third-party-licenses.sh\`（\`make licenses\`）生成，请勿手工编辑。
> This file is generated by \`scripts/gen-third-party-licenses.sh\` (\`make licenses\`). Do not edit by hand.

GoePay 本身以 [Apache License 2.0](LICENSE) 发布（另见 [NOTICE](NOTICE)）。\`goepay\` 二进制与 Docker 镜像中静态链接 / 打包了下列第三方组件，它们各自按所列许可证授权，完整许可证文本见文末。

- **Go 模块**：实际链接进 \`./cmd/goepay\` 的模块（只在测试中使用的模块不进入二进制，不在此列）以及 Go 标准库。
- **前端**：打包进管理后台与商户中心（内嵌在二进制中）的运行时依赖；构建工具、类型声明等开发依赖不进入产物，不在此列。
- **不随分发**：IP 归属地库 ip2region 由 \`make ipdb\` 单独下载，不包含在仓库、二进制与镜像中。

## 1. Go 模块

| 模块 | 版本 | 许可证 | 来源 |
| --- | --- | --- | --- |
| Go 标准库（\`std\`） | go$GOVER | BSD-3-Clause | <https://go.dev/> |
EOF
	cat "$TMP/go_rows"
	cat <<'EOF'

## 2. 前端运行时依赖

| 包 | 版本 | 许可证 | 来源 |
| --- | --- | --- | --- |
EOF
	cat "$TMP/web_rows"
	cat <<'EOF'

## 3. MPL-2.0 组件的源码获取

下列组件以 [Mozilla Public License 2.0](https://www.mozilla.org/en-US/MPL/2.0/) 授权，以**未经修改**的形式静态链接进 `goepay` 二进制。按 MPL-2.0 第 3.2 条，这些组件的源码可以从以下位置获取：

EOF
	if [[ -s "$TMP/mpl" ]]; then
		while read -r path version; do
			echo "- \`$path\` $version："
			case "$path" in
				github.com/*) echo "  - 源码仓库：<https://$path/tree/$version>" ;;
			esac
			echo "  - Go 模块代理：\`go mod download $path@$version\`，或 <https://proxy.golang.org/$path/@v/$version.zip>"
		done < "$TMP/mpl"
	else
		echo "（当前没有 MPL-2.0 组件。）"
	fi
	cat <<'EOF'

GoePay 的完整源码（含 `go.mod` / `go.sum` 中锁定的依赖版本）随每个发布版本在 <https://github.com/nodeloc/goepay> 提供。

## 4. 许可证全文
EOF
	echo
	echo "### Go 标准库 go$GOVER"
	echo
	echo 'LICENSE：'
	echo
	echo '```text'
	cat "$GOROOT_LICENSE"
	echo '```'
	cat "$TMP/go_texts"
	cat "$TMP/web_texts"
} > "$TMP/out.md"

if [[ "$CHECK" == 1 ]]; then
	if ! diff -q "$OUT" "$TMP/out.md" >/dev/null 2>&1; then
		echo "THIRD_PARTY_LICENSES.md 不是最新：请运行 make licenses 并提交结果" >&2
		diff -u "$OUT" "$TMP/out.md" | head -40 >&2 || true
		exit 1
	fi
	echo "THIRD_PARTY_LICENSES.md 已是最新"
else
	cp "$TMP/out.md" "$OUT"
	echo "已生成 $OUT"
fi
