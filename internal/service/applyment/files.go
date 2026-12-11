package applyment

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	ap "github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// MaxFileSize 是单个进件材料的大小上限（5 MiB，与微信支付图片上传上限一致）。
const MaxFileSize = 5 << 20

// 每个商户的进件材料配额。材料加密后存在数据库里（apply_files.data），没有配额时一个商户账号凭上传限速
// （每分钟 60 个 × 5 MiB）一天就能写入几百 GB。一次进件通常只需要十几张图片，下面的额度对正常使用绰绰有余：
//   - 24 小时内最多新增 uploadDayFiles 个 / uploadDayBytes 字节；
//   - 累计最多保存 uploadTotalFiles 个 / uploadTotalBytes 字节（内容相同的文件去重复用，不重复计数）。
//
// 并发上传时可能略微超出（先查后写，不加锁）；上限本身留有余量，不追求精确。
var (
	uploadDayFiles         = 100
	uploadDayBytes   int64 = 200 << 20
	uploadTotalFiles       = 1000
	uploadTotalBytes int64 = 1 << 30
)

// SniffMime 按文件内容（魔数）判断类型，只接受 jpg / png / bmp / pdf；不认识时返回空串。
// 不信任文件名与客户端声明的 Content-Type。
func SniffMime(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}):
		return "image/jpeg"
	case bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}):
		return "image/png"
	case len(data) > 26 && bytes.HasPrefix(data, []byte("BM")):
		return "image/bmp"
	case bytes.HasPrefix(data, []byte("%PDF-")):
		return "application/pdf"
	}
	return ""
}

var mimeExt = map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/bmp": ".bmp", "application/pdf": ".pdf"}

// cleanName 规整文件名：只取最后一段、去掉控制字符、限长，并把扩展名改成与内容一致。
func cleanName(name, mime string) string {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '"' || r == '/' {
			return -1
		}
		return r
	}, name)
	base := strings.TrimSuffix(name, path.Ext(name))
	if base == "" || base == "." {
		base = "file"
	}
	if utf8.RuneCountInString(base) > 60 {
		base = string([]rune(base)[:60])
	}
	return base + mimeExt[mime]
}

// UploadInput 是上传进件材料的入参。
type UploadInput struct {
	MerchantID     int64
	ApplyChannelID int64
	Kind           string // image / file
	Name           string
	Data           []byte
	SkipQuota      bool // 不检查商户的上传配额（仅供后台管理员代传时使用；不得来自请求参数）
}

// Upload 校验并加密保存一份进件材料。同一商户、同一渠道下内容相同的文件直接复用。
// 调用方负责确认商户可以使用该进件渠道。
func (s *Service) Upload(ctx context.Context, in UploadInput) (*model.ApplyFile, error) {
	if len(in.Data) == 0 {
		return nil, model.BadRequest("请选择文件")
	}
	if len(in.Data) > MaxFileSize {
		return nil, model.BadRequest("文件不能超过 5MB")
	}
	mime := SniffMime(in.Data)
	if mime == "" {
		return nil, model.BadRequest("只支持 jpg、png、bmp 图片或 pdf 文件")
	}
	kind := in.Kind
	if kind == "" {
		kind = "image"
	}
	if kind != "image" && kind != "file" {
		return nil, model.BadRequest("文件类型不正确")
	}
	if kind == "image" && mime == "application/pdf" {
		return nil, model.BadRequest("这里只能上传 jpg、png、bmp 图片")
	}
	sum := sha256.Sum256(in.Data)
	sha := hex.EncodeToString(sum[:])
	if dup, err := store.ApplyFileFindDup(ctx, s.d.Pool, in.MerchantID, in.ApplyChannelID, sha); err == nil {
		return dup, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if !in.SkipQuota {
		if err := s.checkUploadQuota(ctx, in.MerchantID, int64(len(in.Data))); err != nil {
			return nil, err
		}
	}
	sealed, err := s.d.Secret.SealBytes(in.Data)
	if err != nil {
		return nil, err
	}
	f := &model.ApplyFile{MerchantID: in.MerchantID, ApplyChannelID: in.ApplyChannelID, Kind: kind,
		Name: cleanName(in.Name, mime), Mime: mime, Size: len(in.Data), SHA256: sha, Data: sealed}
	if err := store.ApplyFileInsert(ctx, s.d.Pool, f); err != nil {
		return nil, err
	}
	return f, nil
}

// checkUploadQuota 检查商户再保存 size 字节的材料是否超出配额（见 uploadDayFiles 等）。
func (s *Service) checkUploadQuota(ctx context.Context, merchantID, size int64) error {
	files, bytes, dayFiles, dayBytes, err := store.ApplyFileUsage(ctx, s.d.Pool, merchantID, s.d.Now().Add(-24*time.Hour))
	if err != nil {
		return err
	}
	if dayFiles >= uploadDayFiles || dayBytes+size > uploadDayBytes {
		return model.TooMany("最近 24 小时上传的进件材料过多，请稍后再试")
	}
	if files >= uploadTotalFiles || bytes+size > uploadTotalBytes {
		s.d.Logger.WarnContext(ctx, "applyment: 商户的进件材料已达到存储上限", "merchant_id", merchantID, "files", files, "bytes", bytes)
		return model.Rejected("进件材料的存储空间已用完，请联系平台处理后再上传")
	}
	return nil
}

// File 读取并解密一份材料。merchantID 非 0 时必须属于该商户，否则按不存在处理。
func (s *Service) File(ctx context.Context, id, merchantID int64) (*model.ApplyFile, []byte, error) {
	f, err := store.ApplyFileGet(ctx, s.d.Pool, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, model.NotFound("文件不存在")
		}
		return nil, nil, err
	}
	if merchantID != 0 && f.MerchantID != merchantID {
		return nil, nil, model.NotFound("文件不存在")
	}
	data, err := s.d.Secret.OpenBytes(f.Data)
	if err != nil {
		s.d.Logger.ErrorContext(ctx, "applyment: 进件材料解密失败", "file_id", f.ID)
		return nil, nil, model.Internal("文件无法读取")
	}
	return f, data, nil
}

// ---------------------------------------------------------------- 字典（银行、支行、地区）

func (s *Service) directory(ctx context.Context, ac *model.ApplyChannel) (ap.Directory, *ap.Env, error) {
	p, err := pluginOf(ac.Plugin)
	if err != nil {
		return nil, nil, err
	}
	d, ok := p.(ap.Directory)
	if !ok {
		return nil, nil, model.BadRequest("该进件渠道不提供此字典")
	}
	env, err := s.env(ctx, ac)
	if err != nil {
		return nil, nil, err
	}
	return d, env, nil
}

func cleanKeyword(s string) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > 50 {
		s = string([]rune(s)[:50])
	}
	return s
}

func cleanPage(p int) int {
	if p < 1 {
		return 1
	}
	if p > 200 {
		return 200
	}
	return p
}

// Banks 查询开户银行列表；返回结果与「是否还有下一页」。
func (s *Service) Banks(ctx context.Context, ac *model.ApplyChannel, accountType, keyword string, page int) ([]ap.Option, bool, error) {
	d, env, err := s.directory(ctx, ac)
	if err != nil {
		return nil, false, err
	}
	items, more, err := d.Banks(ctx, env, cleanKeyword(accountType), cleanKeyword(keyword), cleanPage(page))
	if err != nil {
		return nil, false, upstreamErr(err)
	}
	return nonNil(items), more, nil
}

// Branches 查询开户支行列表。
func (s *Service) Branches(ctx context.Context, ac *model.ApplyChannel, bank, city, keyword string, page int) ([]ap.Option, bool, error) {
	if strings.TrimSpace(bank) == "" || strings.TrimSpace(city) == "" {
		return nil, false, model.BadRequest("请先选择开户银行与开户城市")
	}
	d, env, err := s.directory(ctx, ac)
	if err != nil {
		return nil, false, err
	}
	items, more, err := d.Branches(ctx, env, cleanKeyword(bank), cleanKeyword(city), cleanKeyword(keyword), cleanPage(page))
	if err != nil {
		return nil, false, upstreamErr(err)
	}
	return nonNil(items), more, nil
}

// Regions 查询下级地区（parent 为空取省级）。
func (s *Service) Regions(ctx context.Context, ac *model.ApplyChannel, parent string) ([]ap.Option, error) {
	d, env, err := s.directory(ctx, ac)
	if err != nil {
		return nil, err
	}
	items, err := d.Regions(ctx, env, cleanKeyword(parent))
	if err != nil {
		return nil, upstreamErr(err)
	}
	return nonNil(items), nil
}

func nonNil(v []ap.Option) []ap.Option {
	if v == nil {
		return []ap.Option{}
	}
	return v
}
