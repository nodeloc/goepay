package subchannel_test

import (
	"net/http"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/subchannel"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 回归（安全审查 L2）：商户不能修改 / 启停平台添加的子通道，也不能重新启用被管理员停用的子通道。
func TestMerchantCannotTouchPlatformOrLockedSub(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.Mode = model.ChannelModeDirect })
	ctx := testutil.Ctx(t)
	e.conf(sysconf.KeySubChannelSelfService, "1")
	e.conf(sysconf.KeySubChannelReview, "0")
	if _, err := e.s.SetChannelFeatures(ctx, e.ch.ID, subchannel.Features{SubSelfService: boolp(true)}); err != nil {
		t.Fatal(err)
	}

	// 平台添加的子通道
	platform, err := e.s.Create(ctx, subchannel.Input{ChannelID: e.ch.ID, MerchantID: e.m.ID, Name: str("平台加的"),
		Config: map[string]string{"secret": longSecret}}, false)
	if err != nil || platform.Source != model.SubSourceAdmin {
		t.Fatalf("%+v %v", platform, err)
	}
	_, _, err = e.s.Update(ctx, platform.ID, subchannel.Input{Config: map[string]string{"secret": "merchant-own-secret"}}, e.m.ID)
	wantStatus(t, err, http.StatusUnprocessableEntity)
	// 平台添加的：商户可以停用（止损），但不能自行启用
	if p2, err := e.s.SetStatus(ctx, platform.ID, false, e.m.ID); err != nil || p2.Status != model.SubChannelOff {
		t.Fatalf("商户应能停用平台添加的子通道：%+v %v", p2, err)
	}
	_, err = e.s.SetStatus(ctx, platform.ID, true, e.m.ID)
	wantStatus(t, err, http.StatusUnprocessableEntity)

	// 商户自助添加、被管理员停用的子通道
	own, err := e.s.Create(ctx, subchannel.Input{ChannelID: e.ch.ID, MerchantID: e.m.ID, Name: str("自己加的"),
		Config: map[string]string{"secret": longSecret}}, true)
	if err != nil || own.Status != model.SubChannelOn {
		t.Fatalf("%+v %v", own, err)
	}
	if own, err = e.s.SetStatus(ctx, own.ID, false, 0); err != nil || !own.AdminLocked {
		t.Fatalf("管理员停用应加锁：%+v %v", own, err)
	}
	_, err = e.s.SetStatus(ctx, own.ID, true, e.m.ID)
	wantStatus(t, err, http.StatusUnprocessableEntity)
	// 改参数也不能借机重新启用（关闭审核时原本会直接启用）
	own, _, err = e.s.Update(ctx, own.ID, subchannel.Input{Config: map[string]string{"secret": "changed-secret-value"}}, e.m.ID)
	if err != nil || own.Status != model.SubChannelOff {
		t.Fatalf("被平台停用的子通道改参数后应保持停用：%+v %v", own, err)
	}
	// 管理员重新启用后解除锁定；商户自己停用的可以自己再启用
	if own, err = e.s.SetStatus(ctx, own.ID, true, 0); err != nil || own.AdminLocked || own.Status != model.SubChannelOn {
		t.Fatalf("管理员启用应解锁：%+v %v", own, err)
	}
	if own, err = e.s.SetStatus(ctx, own.ID, false, e.m.ID); err != nil || own.AdminLocked {
		t.Fatalf("商户自己停用不加锁：%+v %v", own, err)
	}
	if own, err = e.s.SetStatus(ctx, own.ID, true, e.m.ID); err != nil || own.Status != model.SubChannelOn {
		t.Fatalf("商户自己停用的可以再启用：%+v %v", own, err)
	}
	// 管理员经 Update 停用同样加锁
	off := int16(model.SubChannelOff)
	if own, _, err = e.s.Update(ctx, own.ID, subchannel.Input{Status: &off}, 0); err != nil || !own.AdminLocked {
		t.Fatalf("管理员经修改停用应加锁：%+v %v", own, err)
	}
	_, err = e.s.SetStatus(ctx, own.ID, true, e.m.ID)
	wantStatus(t, err, http.StatusUnprocessableEntity)
}
