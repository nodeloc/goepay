package importer

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/sign"
)

// 本文件：系统配置、管理员、支付方式、公众号、通道、轮询组、用户组、商户及其附属数据的导入。

func moneyOf(v int64) money.Amount { return money.Amount(v) }

// ---------------------------------------------------------------- config → sys_config

func (im *importer) stepConfig(ctx context.Context) error {
	st := im.rep.table("config", "sys_config")
	src := map[string]string{}
	present, err := im.each(ctx, "config", "k", st, func(r Row) error {
		src[r.Str("k")] = r.Str("v")
		return nil
	})
	if err != nil || !present {
		return err
	}
	m := mapSysConfig(src, sysconf.Lookup, confOptions{SkipSiteURL: im.opts.SkipSiteURL})
	for _, n := range m.Notes {
		im.rep.warn("config", "", n)
	}
	if im.opts.SkipSiteURL {
		im.rep.warn("config", "siteurl", "按 --skip-site-url 的要求没有带入站点地址，新站使用启动配置 GOEPAY_SITE_URL")
	}

	written := []string{}
	keys := make([]string, 0, len(m.Values))
	for k := range m.Values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		d, _ := sysconf.Lookup(k)
		v := m.Values[k]
		if d.Secret {
			if v, err = im.seal(v); err != nil {
				return fmt.Errorf("加密配置项 %s 失败：%w", k, err)
			}
		}
		if err := im.setConfig(ctx, k, v, d.Secret); err != nil {
			return err
		}
		written = append(written, k)
	}

	// 平台 RSA 密钥对：商户用平台公钥验证回调与接口响应的签名，必须原样带入
	priv, pub := strings.TrimSpace(src[srcPrivateKey]), strings.TrimSpace(src[srcPublicKey])
	switch {
	case priv == "" && pub == "":
		im.rep.warn("config", "", "源库没有平台 RSA 密钥对：GoePay 首次启动时会自动生成新的密钥对（只影响使用 RSA 接口的商户）")
	case priv == "" || pub == "":
		im.rep.warn("config", "", "源库的平台 RSA 密钥对不完整，未带入；GoePay 会生成新的密钥对，使用 RSA 接口的商户需要更换平台公钥")
	default:
		pk, err1 := sign.ParsePrivateKey(priv)
		pubKey, err2 := sign.ParsePublicKey(pub)
		normPub, err3 := sign.NormalizePublicKey(pub)
		if err1 != nil || err2 != nil || err3 != nil || !pk.PublicKey.Equal(pubKey) {
			im.rep.warn("config", "", "源库的平台 RSA 私钥与公钥无法解析或不匹配，未带入；使用 RSA 接口的商户需要更换平台公钥")
			break
		}
		sealed, err := im.seal(priv)
		if err != nil {
			return fmt.Errorf("加密平台私钥失败：%w", err)
		}
		var existed int
		if err := im.tx.QueryRow(ctx, `SELECT count(*) FROM sys_config WHERE k = $1 AND v <> ''`, sysconf.KeyPlatformPrivateKey).Scan(&existed); err != nil {
			return err
		}
		if err := im.setConfig(ctx, sysconf.KeyPlatformPrivateKey, sealed, true); err != nil {
			return err
		}
		if err := im.setConfig(ctx, sysconf.KeyPlatformPublicKey, normPub, false); err != nil {
			return err
		}
		written = append(written, sysconf.KeyPlatformPrivateKey, sysconf.KeyPlatformPublicKey)
		if existed > 0 {
			im.rep.warn("config", "", "目标库原有的平台 RSA 密钥对已被源站的密钥对覆盖（保证现有商户无需更换平台公钥）")
		}
	}

	im.rep.UnmappedConfig = unmappedKeys(src, m.Used)
	st.Skipped = int64(len(im.rep.UnmappedConfig))
	st.Imported = int64(len(written))
	st.countSQL, st.countArgs = `SELECT count(*) FROM sys_config WHERE k = ANY($1)`, []any{written}
	return nil
}

func (im *importer) setConfig(ctx context.Context, k, v string, secret bool) error {
	_, err := im.tx.Exec(ctx, `
		INSERT INTO sys_config (k, v, is_secret, updated_at) VALUES ($1, $2, $3, now())
		ON CONFLICT (k) DO UPDATE SET v = EXCLUDED.v, is_secret = EXCLUDED.is_secret, updated_at = now()`, k, v, secret)
	if err != nil {
		return fmt.Errorf("写入配置项 %s 失败：%w", k, err)
	}
	return nil
}

// ---------------------------------------------------------------- adminuser → admin_users

func (im *importer) stepAdmins(ctx context.Context) error {
	st := im.rep.table("adminuser", "admin_users")
	existing := map[string]int64{}
	rows, err := im.tx.Query(ctx, `SELECT id, username FROM admin_users`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return err
		}
		existing[name] = id
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	imported := []string{}
	present, err := im.each(ctx, "adminuser", "uid", st, func(r Row) error {
		key := "uid=" + r.Str("uid")
		a, notes, err := mapAdmin(r, im.seal)
		if err != nil {
			if se, ok := err.(errSkip); ok {
				im.skipRow(st, key, se.msg)
				return nil
			}
			return err
		}
		if id, dup := existing[a.Username]; dup {
			im.adminIDs[r.Int("uid")] = id
			im.skipRow(st, key, "目标库已有同名管理员，保留现有账号，未覆盖")
			return nil
		}
		for _, n := range notes {
			im.rep.warn("adminuser", key, n)
		}
		var id int64
		err = im.tx.QueryRow(ctx, `
			INSERT INTO admin_users (username, password_hash, totp_secret, totp_enabled, is_super, permissions, status,
				last_login_at, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, COALESCE($9, now()), now()) RETURNING id`,
			a.Username, a.PasswordHash, a.TOTPSecret, a.TOTPEnabled, a.IsSuper, a.Permissions, a.Status,
			a.LastLoginAt, nullTime(a.CreatedAt)).Scan(&id)
		if err != nil {
			return fmt.Errorf("写入管理员（%s）失败：%w", key, err)
		}
		existing[a.Username] = id
		im.adminIDs[r.Int("uid")] = id
		imported = append(imported, a.Username)
		st.Imported++
		return nil
	})
	if err != nil {
		return err
	}
	if !present {
		im.rep.warn("adminuser", "", "源库没有管理员表（这类版本把后台账号放在系统配置里，口令是明文）：管理员未迁移，请执行 goepay admin create 创建")
		return nil
	}
	st.countSQL, st.countArgs = `SELECT count(*) FROM admin_users WHERE username = ANY($1)`, []any{imported}
	return nil
}

// ---------------------------------------------------------------- type → pay_types

func (im *importer) stepPayTypes(ctx context.Context) error {
	st := im.rep.table("type", "pay_types")
	type payType struct {
		id, device, status int64
		name, show         string
	}
	var list []payType
	seen := map[string]bool{}
	present, err := im.each(ctx, "type", "id", st, func(r Row) error {
		pt := payType{id: r.Int("id"), device: r.Int("device"), status: r.Int("status"), name: r.Trim("name"), show: r.Trim("showname")}
		key := "id=" + r.Str("id")
		switch {
		case pt.id <= 0 || pt.name == "":
			im.skipRow(st, key, "支付方式 ID 或调用值为空")
			return nil
		case pt.device < model.PayDeviceAll || pt.device > model.PayDeviceMobile:
			im.skipRow(st, key, "适用设备取值不在支持范围内")
			return nil
		case seen[pt.name+"/"+strconv.FormatInt(pt.device, 10)]:
			im.skipRow(st, key, "调用值与适用设备的组合重复")
			return nil
		}
		seen[pt.name+"/"+strconv.FormatInt(pt.device, 10)] = true
		if pt.show == "" {
			pt.show = pt.name
		}
		if pt.status != model.StatusOn {
			pt.status = model.StatusOff
		}
		list = append(list, pt)
		return nil
	})
	if err != nil || !present || len(list) == 0 {
		return err // 源库没有支付方式：保留目标库迁移脚本预置的那几种
	}

	// 源库的支付方式按原 ID 写入（订单、通道都按原 ID 引用它们）。目标库里已有的支付方式：
	//   - 与源库同 ID：被源库的定义覆盖；若它的调用值在源库里不存在（GoePay 内置而源站没有的方式），换一个新 ID 保留下来；
	//   - 与源库不同 ID 但调用值相同：删除（由源库那一行取代）；
	//   - 其余：原样保留。
	type existing struct {
		id, device, status, sort int64
		name, show               string
	}
	var olds []existing
	rows, err := im.tx.Query(ctx, `SELECT id, name, show_name, device, sort, status FROM pay_types ORDER BY id`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var e existing
		if err := rows.Scan(&e.id, &e.name, &e.show, &e.device, &e.sort, &e.status); err != nil {
			rows.Close()
			return err
		}
		olds = append(olds, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	srcByID := map[int64]payType{}
	ids := make([]int64, len(list))
	for i, pt := range list {
		ids[i] = pt.id
		srcByID[pt.id] = pt
	}
	var relocate []existing
	var drop []int64
	for _, e := range olds {
		nameInSource := seen[e.name+"/"+strconv.FormatInt(e.device, 10)]
		spt, idInSource := srcByID[e.id]
		switch {
		case idInSource && spt.name == e.name && spt.device == e.device:
			// 同一种方式：直接覆盖
		case idInSource:
			// 这个 ID 在源库里是另一种方式：现有引用的含义会改变，必须没有引用才能继续
			var used bool
			if err := im.tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM channels WHERE pay_type_id = $1)
				OR EXISTS(SELECT 1 FROM channel_rolls WHERE pay_type_id = $1)
				OR EXISTS(SELECT 1 FROM group_pay_rules WHERE pay_type_id = $1)
				OR EXISTS(SELECT 1 FROM orders WHERE pay_type_id = $1)`, e.id).Scan(&used); err != nil {
				return err
			}
			if used {
				return model.Conflict("目标库的支付方式 %d（%s）已被通道 / 订单引用，而源库中该 ID 是另一种支付方式（%s），无法按原 ID 导入", e.id, e.name, spt.name)
			}
			if !nameInSource {
				relocate = append(relocate, e)
			}
		case nameInSource:
			drop = append(drop, e.id)
		}
	}
	// 先把将被覆盖的行改成临时名字，避免 (name, device) 唯一约束在逐行更新时误撞
	if _, err := im.tx.Exec(ctx, `UPDATE pay_types SET name = '~import~' || id WHERE id = ANY($1)`, ids); err != nil {
		return err
	}
	if len(drop) > 0 {
		if _, err := im.tx.Exec(ctx, `DELETE FROM pay_types WHERE id = ANY($1)`, drop); err != nil {
			return fmt.Errorf("移除与源库重名的支付方式失败（可能仍被通道引用）：%w", err)
		}
	}
	im.payTypes = map[int]bool{}
	for _, pt := range list {
		_, err := im.tx.Exec(ctx, `
			INSERT INTO pay_types (id, name, show_name, device, sort, status) VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, show_name = EXCLUDED.show_name,
				device = EXCLUDED.device, sort = EXCLUDED.sort, status = EXCLUDED.status`,
			pt.id, pt.name, pt.show, pt.device, pt.id, pt.status)
		if err != nil {
			return fmt.Errorf("写入支付方式（id=%d）失败：%w", pt.id, err)
		}
		im.payTypes[int(pt.id)] = true
		st.Imported++
	}
	if len(relocate) > 0 {
		// 新 ID 取自自增序列；先确保序列不落后于已有的最大 ID（setval 只前进，演练时执行也无害）
		if err := im.syncPayTypeSeq(ctx); err != nil {
			return err
		}
		for _, e := range relocate {
			var newID int64
			if err := im.tx.QueryRow(ctx, `INSERT INTO pay_types (name, show_name, device, sort, status) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
				e.name, e.show, e.device, e.sort, e.status).Scan(&newID); err != nil {
				return fmt.Errorf("保留内置支付方式 %s 失败：%w", e.name, err)
			}
			im.payTypes[int(newID)] = true
			im.rep.rewrite("type", fmt.Sprintf("id=%d", e.id), fmt.Sprintf("目标库内置的支付方式 %s 与源库 ID 冲突，已改用新 ID %d 保留", e.name, newID))
		}
	}
	for _, e := range olds {
		if _, ok := srcByID[e.id]; !ok {
			im.payTypes[int(e.id)] = true
		}
	}
	for _, id := range drop {
		delete(im.payTypes, int(id))
	}
	st.countSQL, st.countArgs = `SELECT count(*) FROM pay_types WHERE id = ANY($1)`, []any{ids}
	return nil
}

// ---------------------------------------------------------------- weixin → wx_accounts

func (im *importer) stepWeixin(ctx context.Context) error {
	st := im.rep.table("weixin", "wx_accounts")
	st.countSQL = `SELECT count(*) FROM wx_accounts`
	_, err := im.each(ctx, "weixin", "id", st, func(r Row) error {
		id, kind := r.Int("id"), r.Int("type")
		key := "id=" + r.Str("id")
		if id <= 0 || (kind != model.WxKindMP && kind != model.WxKindMini) {
			im.skipRow(st, key, "ID 无效或类型不是公众号 / 小程序")
			return nil
		}
		if r.Trim("appid") == "" {
			im.skipRow(st, key, "AppID 为空")
			return nil
		}
		sealed, err := im.seal(r.Str("appsecret"))
		if err != nil {
			return err
		}
		status := int64(model.StatusOff)
		if r.Int("status") == 1 {
			status = model.StatusOn
		}
		name := r.Trim("name")
		if name == "" {
			name = r.Trim("appid")
		}
		im.wxAccounts[id] = true
		st.Imported++
		return im.w.add(ctx, "wx_accounts "+key, nil, `
			INSERT INTO wx_accounts (id, kind, name, appid, appsecret, status, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, COALESCE($7, now()))`,
			id, kind, name, r.Trim("appid"), sealed, status, optionalTime(r.Str("addtime")))
	})
	return err
}

// ---------------------------------------------------------------- channel → channels

func (im *importer) stepChannels(ctx context.Context) error {
	st := im.rep.table("channel", "channels")
	st.countSQL = `SELECT count(*) FROM channels`
	var forcedOff int64
	_, err := im.each(ctx, "channel", "id", st, func(r Row) error {
		id := r.Int("id")
		key := "id=" + r.Str("id")
		typeID := int(r.Int("type"))
		plugin := r.Trim("plugin")
		switch {
		case id <= 0 || plugin == "":
			im.skipRow(st, key, "通道 ID 或插件名为空")
			return nil
		case !im.payTypes[typeID]:
			im.skipRow(st, key, fmt.Sprintf("所属支付方式 %d 不存在", typeID))
			return nil
		}
		rate, ok := percentToBP(r.Str("rate"))
		if !ok {
			im.skipRow(st, key, "分成比例不是 0~100 的百分比")
			return nil
		}
		cost, ok := percentToBP(r.Str("costrate"))
		if !ok {
			if r.Trim("costrate") != "" {
				im.rep.rewrite("channel", key, "通道成本不是 0~100 的百分比，已按 0 处理")
			}
			cost = 0
		}
		mode := int16(model.ChannelModePlatform)
		if r.Int("mode") == 1 {
			mode = model.ChannelModeDirect
		}
		status := int16(model.StatusOff)
		if r.Int("status") == 1 {
			status = model.StatusOn
		}

		// 通道参数
		srcConf, err := decodeChannelConfig(r.Str("config"))
		if err != nil {
			im.rep.warn("channel", key, "通道参数无法解析（不是 JSON 对象），已按空参数导入并关闭通道")
			srcConf, status = map[string]string{}, model.StatusOff
		}
		if len(srcConf) == 0 {
			for _, c := range legacyChannelColumns { // 早期版本把参数放在列里
				if v := r.Str(c); strings.TrimSpace(v) != "" {
					srcConf[c] = v
				}
			}
		}
		var info *channel.Info
		if in, ok := im.plugins[plugin]; ok {
			info = &in
		}
		res := mapChannelConfig(srcConf, info, im.readCert)
		for _, n := range res.Notes {
			im.rep.warn("channel", key, n)
		}
		if len(res.Unmapped) > 0 {
			im.rep.UnmappedChannel[id] = res.Unmapped
		}
		if info == nil {
			if status == model.StatusOn {
				im.rep.rewrite("channel", key, "GoePay 没有插件「"+plugin+"」，通道已导入为关闭状态（参数原样加密保存）")
			} else {
				im.rep.warn("channel", key, "GoePay 没有插件「"+plugin+"」，该通道无法启用")
			}
			status = model.StatusOff
		} else if len(res.Missing) > 0 {
			msg := "缺少必填参数 " + strings.Join(res.Missing, ", ")
			if status == model.StatusOn {
				im.rep.rewrite("channel", key, msg+"，通道已导入为关闭状态，补全后再开启")
			} else {
				im.rep.warn("channel", key, msg)
			}
			status = model.StatusOff
		}
		if im.opts.DisableChannels && status == model.StatusOn {
			status = model.StatusOff
			forcedOff++
		}
		sealedConf, err := im.d.Secret.SealJSON(res.Config)
		if err != nil {
			return err
		}
		appTypes, dropped := filterAppTypes(splitCSV(r.Str("apptype")), info)
		if len(dropped) > 0 {
			im.rep.rewrite("channel", key, "目标插件不支持的子产品编号已去掉："+strings.Join(dropped, ", "))
		}

		// 限额与时段
		var dayLimit money.Amount
		if n := r.Int("daytop"); n > 0 {
			dayLimit = money.Amount(n * 100) // 源库单位是元（整数）
		}
		dayMax := r.Int("daymaxorder")
		if dayMax < 0 {
			dayMax = 0
		}
		start, stop := hourOrNil(r, "timestart"), hourOrNil(r, "timestop")
		if start == nil || stop == nil || *start == *stop {
			start, stop = nil, nil
		}
		wxRef := func(col, what string) *int64 {
			v := r.Int(col)
			if v <= 0 {
				return nil
			}
			if !im.wxAccounts[v] {
				im.rep.rewrite("channel", key, fmt.Sprintf("绑定的%s %d 不存在，已解除绑定", what, v))
				return nil
			}
			return &v
		}
		if r.Int("rate_limit_count") > 0 || r.Trim("ordername") != "" || r.Trim("ordername_rules") != "" {
			im.rep.warn("channel", key, "通道级的下单频率限制 / 自定义商品名规则没有对应功能，未迁移")
		}

		name := r.Trim("name")
		if name == "" {
			name = plugin + "#" + r.Str("id")
		}
		im.channels[id] = channelState{RateBP: rate, Mode: mode}
		st.Imported++
		return im.w.add(ctx, "channels "+key, nil, `
			INSERT INTO channels (id, pay_type_id, plugin, name, mode, rate_bp, cost_bp, status, app_types, config,
				pay_min, pay_max, day_limit, day_max_orders, time_start, time_stop, wx_mp_id, wx_mini_id, last_paid_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)`,
			id, typeID, plugin, name, mode, int32(rate), int32(cost), status, appTypes, sealedConf,
			optionalFen(r.Str("paymin")), optionalFen(r.Str("paymax")), dayLimit, dayMax, start, stop,
			wxRef("appwxmp", "公众号"), wxRef("appwxa", "小程序"), optionalTime(r.Str("paytime")))
	})
	if forcedOff > 0 {
		im.rep.warn("channel", "", fmt.Sprintf("按 --disable-channels 的要求，%d 个在源站开启的通道已导入为关闭状态；正式切换时在后台逐个开启", forcedOff))
	}
	return err
}

// ---------------------------------------------------------------- roll → channel_rolls

func (im *importer) stepRolls(ctx context.Context) error {
	st := im.rep.table("roll", "channel_rolls")
	st.countSQL = `SELECT count(*) FROM channel_rolls`
	_, err := im.each(ctx, "roll", "id", st, func(r Row) error {
		id := r.Int("id")
		key := "id=" + r.Str("id")
		typeID := int(r.Int("type"))
		if id <= 0 || !im.payTypes[typeID] {
			im.skipRow(st, key, fmt.Sprintf("轮询组 ID 无效或所属支付方式 %d 不存在", typeID))
			return nil
		}
		kind := int16(model.RollSequential)
		switch r.Int("kind") {
		case 1:
			kind = model.RollWeighted
		case 0:
		default:
			im.rep.rewrite("roll", key, "原轮询方式为「首个可用通道优先」，GoePay 没有对应方式，已改为顺序轮询")
		}
		var items []model.RollItem
		for _, it := range parseRollInfo(r.Str("info")) {
			if _, ok := im.channels[it.ChannelID]; !ok {
				im.rep.rewrite("roll", key, fmt.Sprintf("轮询组里的通道 %d 不存在，已移除", it.ChannelID))
				continue
			}
			items = append(items, it)
		}
		if items == nil {
			items = []model.RollItem{}
		}
		itemsJSON, _ := json.Marshal(items)
		status := int16(model.StatusOff)
		if r.Int("status") == 1 {
			status = model.StatusOn
		}
		name := r.Trim("name")
		if name == "" {
			name = "轮询组" + r.Str("id")
		}
		im.rolls[id] = true
		st.Imported++
		return im.w.add(ctx, "channel_rolls "+key, nil, `
			INSERT INTO channel_rolls (id, pay_type_id, name, kind, items, status) VALUES ($1, $2, $3, $4, $5::jsonb, $6)`,
			id, typeID, name, kind, string(itemsJSON), status)
	})
	return err
}

// ---------------------------------------------------------------- group → merchant_groups + group_pay_rules

func (im *importer) stepGroups(ctx context.Context) error {
	st := im.rep.table("group", "merchant_groups")
	imported := []int64{}
	var ruleCount int64
	chanSet := map[int64]bool{}
	for id := range im.channels {
		chanSet[id] = true
	}
	present, err := im.each(ctx, "group", "gid", st, func(r Row) error {
		gid := r.Int("gid")
		key := "gid=" + r.Str("gid")
		if gid < 0 {
			im.skipRow(st, key, "用户组 ID 无效")
			return nil
		}
		name := r.Trim("name")
		if name == "" {
			name = "用户组" + r.Str("gid")
		}

		// 组级覆盖配置（易支付的 config 列）：只带入结算 / 代付相关、且 GoePay 有对应配置项的
		settings := map[string]string{}
		if raw := r.Trim("config"); raw != "" && raw != "null" && raw != "[]" {
			var cfg map[string]any
			if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
				im.rep.warn("group", key, "组级覆盖配置不是合法的 JSON，未迁移")
			} else {
				src := map[string]string{}
				for k, v := range cfg {
					if s := anyToString(v); s != "" {
						src[k] = s
					}
				}
				m := mapSysConfig(src, sysconf.Lookup, confOptions{GroupScope: true})
				settings = m.Values
				if un := unmappedKeys(src, m.Used); len(un) > 0 {
					im.rep.warn("group", key, "组级覆盖配置中没有对应项、未迁移的 key："+strings.Join(un, ", "))
				}
			}
		}
		settingsJSON, _ := json.Marshal(settings)
		if r.Int("isbuy") == 1 {
			im.rep.warn("group", key, "该用户组在源站可付费购买（价格、有效期）：属于扩展功能，相关设置未迁移")
		}

		// 先写用户组（规则有外键依赖），gid=0 是默认组，目标库已有同 ID 的行
		if err := im.w.flush(ctx); err != nil {
			return err
		}
		_, err := im.tx.Exec(ctx, `
			INSERT INTO merchant_groups (id, name, sort, settings) VALUES ($1, $2, $3, $4::jsonb)
			ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, sort = EXCLUDED.sort, settings = EXCLUDED.settings`,
			gid, name, r.Int("sort"), string(settingsJSON))
		if err != nil {
			return fmt.Errorf("写入用户组（%s）失败：%w", key, err)
		}
		im.groups[gid] = true
		imported = append(imported, gid)
		st.Imported++

		// 支付方式规则在易支付的 info 列
		rules, notes, err := mapGroupRules(gid, r.Str("info"), ruleContext{PayTypes: im.payTypes, Channels: chanSet, Rolls: im.rolls})
		if err != nil {
			im.rep.warn("group", key, err.Error()+"，该组的支付方式规则未迁移（按「自动」处理）")
			return nil
		}
		for _, n := range notes {
			im.rep.rewrite("group", key, n)
		}
		for _, rule := range rules {
			var rate *int32
			if rule.RateBP != nil {
				v := int32(*rule.RateBP)
				rate = &v
			}
			ruleCount++
			err := im.w.add(ctx, fmt.Sprintf("group_pay_rules %s type=%d", key, rule.PayTypeID), nil, `
				INSERT INTO group_pay_rules (group_id, pay_type_id, mode, channel_id, roll_id, rate_bp) VALUES ($1, $2, $3, $4, $5, $6)
				ON CONFLICT (group_id, pay_type_id) DO UPDATE SET mode = EXCLUDED.mode, channel_id = EXCLUDED.channel_id,
					roll_id = EXCLUDED.roll_id, rate_bp = EXCLUDED.rate_bp`,
				rule.GroupID, rule.PayTypeID, rule.Mode, rule.ChannelID, rule.RollID, rate)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil || !present {
		return err
	}
	st.countSQL, st.countArgs = `SELECT count(*) FROM merchant_groups WHERE id = ANY($1)`, []any{imported}
	im.rep.Counters["导入的用户组支付规则（group_pay_rules）"] = ruleCount
	return nil
}

// ---------------------------------------------------------------- user → merchants

func (im *importer) stepMerchants(ctx context.Context) error {
	st := im.rep.table("user", "merchants")
	st.countSQL = `SELECT count(*) FROM merchants`
	mc := &merchantContext{Groups: im.groups, SeenEmails: map[string]int64{}, SeenPhones: map[string]int64{}}
	bal := im.sum(sumBalance)
	_, err := im.each(ctx, "user", "uid", st, func(r Row) error {
		key := "uid=" + r.Str("uid")
		raw, _ := yuanToFen(r.Str("money"))
		bal.Source += raw
		m, notes, err := mapMerchant(r, mc, im.seal)
		if err != nil {
			if se, ok := err.(errSkip); ok {
				bal.Skipped += raw
				im.skipRow(st, key, se.msg)
				return nil
			}
			return err
		}
		for _, n := range notes {
			im.rep.rewrite("user", key, n)
		}
		im.merchants[m.ID] = true
		im.srcBalances[m.ID] = m.Balance
		if !m.CreatedAt.IsZero() {
			im.created[m.ID] = m.CreatedAt
		}
		st.Imported++
		return im.w.add(ctx, "merchants "+key, nil, `
			INSERT INTO merchants (id, group_id, parent_id, api_key, key_type, public_key, password_hash, email, phone, qq, site_url,
				balance, settle_type, settle_account, settle_name, status, pay_status, settle_status,
				refund_enabled, transfer_enabled, key_login, fee_mode, pay_min, pay_max,
				totp_secret, totp_enabled, settings, last_login_at, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11,
				$12, $13, $14, $15, $16, $17, $18,
				$19, $20, $21, $22, $23, $24,
				$25, $26, $27::jsonb, $28, COALESCE($29, now()), now())`,
			m.ID, m.GroupID, m.ParentID, m.APIKey, m.KeyType, m.PublicKey, m.PasswordHash, m.Email, m.Phone, m.QQ, m.SiteURL,
			int64(m.Balance), m.SettleType, m.SettleAccount, m.SettleName, m.Status, m.PayStatus, m.SettleStatus,
			m.RefundEnabled, m.TransferEnabled, m.KeyLogin, m.FeeMode, m.PayMin, m.PayMax,
			m.TOTPSecret, m.TOTPEnabled, string(m.Settings), m.LastLoginAt, nullTime(m.CreatedAt))
	})
	return err
}

// ---------------------------------------------------------------- domain → merchant_domains

func (im *importer) stepDomains(ctx context.Context) error {
	st := im.rep.table("domain", "merchant_domains")
	st.countSQL = `SELECT count(*) FROM merchant_domains`
	seen := map[string]bool{}
	_, err := im.each(ctx, "domain", "id", st, func(r Row) error {
		uid, domain := r.Int("uid"), strings.ToLower(r.Trim("domain"))
		key := "id=" + r.Str("id")
		status := r.Int("status")
		switch {
		case domain == "":
			im.skipRow(st, key, "域名为空")
			return nil
		case !im.merchants[uid]:
			im.skipRow(st, key, fmt.Sprintf("所属商户 %d 不存在", uid))
			return nil
		case seen[strconv.FormatInt(uid, 10)+"/"+domain]:
			im.skipRow(st, key, "同一商户下域名重复")
			return nil
		case status < model.DomainPending || status > model.DomainRejected:
			status = model.DomainPending
		}
		seen[strconv.FormatInt(uid, 10)+"/"+domain] = true
		st.Imported++
		return im.w.add(ctx, "merchant_domains "+key, nil, `
			INSERT INTO merchant_domains (merchant_id, domain, status, created_at) VALUES ($1, $2, $3, COALESCE($4, now()))`,
			uid, domain, status, optionalTime(r.Str("addtime")))
	})
	return err
}

// ---------------------------------------------------------------- invitecode → invite_codes

func (im *importer) stepInvites(ctx context.Context) error {
	st := im.rep.table("invitecode", "invite_codes")
	st.countSQL = `SELECT count(*) FROM invite_codes`
	seen := map[string]bool{}
	_, err := im.each(ctx, "invitecode", "id", st, func(r Row) error {
		code := r.Trim("code")
		key := "id=" + r.Str("id")
		if code == "" || seen[code] {
			im.skipRow(st, key, "邀请码为空或重复")
			return nil
		}
		seen[code] = true
		status := int16(model.InviteUnused)
		var usedBy *int64
		if r.Int("status") == 1 {
			status = model.InviteUsed
			if uid := r.Int("uid"); uid > 0 {
				usedBy = &uid
			}
		}
		st.Imported++
		return im.w.add(ctx, "invite_codes "+key, nil, `
			INSERT INTO invite_codes (code, status, used_by, created_at, used_at) VALUES ($1, $2, $3, COALESCE($4, now()), $5)`,
			code, status, usedBy, optionalTime(r.Str("addtime")), optionalTime(r.Str("usetime")))
	})
	return err
}
