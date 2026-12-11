package admin_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/oauthlogin"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestMerchantIdentitiesAdmin(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	for _, it := range []model.MerchantIdentity{
		{MerchantID: m.ID, Provider: "wechat", AppID: "wx0000000000000001", OpenID: "openid-admin-1", Nickname: "微信昵称"},
		{MerchantID: m.ID, Provider: "phone", OpenID: "13800000001"},
	} {
		it := it
		if err := store.IdentityInsert(e.ctx, e.a.Pool, &it); err != nil {
			t.Fatal(err)
		}
	}
	viewer := e.as(e.newAdmin(model.PermMerchantView))
	r := viewer.get("/merchants/"+id(m.ID)+"/identities").ok().lacks("openid-admin-1", "13800000001")
	if n := len(r.list("items")); n != 2 || !strings.Contains(string(r.Raw), "138****0001") {
		t.Fatalf("绑定列表不正确：%s", r.Raw)
	}
	viewer.get("/merchants/999999999/identities").fail(http.StatusNotFound, 0)
	// 只读权限不能解绑
	viewer.del("/merchants/"+id(m.ID)+"/identities/wechat").fail(http.StatusForbidden, 0)

	editor := e.newAdmin(model.PermMerchantEdit)
	ec := e.as(editor)
	ec.del("/merchants/"+id(m.ID)+"/identities/phone").fail(http.StatusNotFound, 0) // 手机号不经此接口解绑
	ec.del("/merchants/" + id(m.ID) + "/identities/wechat").ok()
	ec.del("/merchants/"+id(m.ID)+"/identities/wechat").fail(http.StatusNotFound, 0)
	if len(e.audits(editor.ID, oauthlogin.ActionAdminUnbind)) != 1 {
		t.Fatalf("解绑应写审计")
	}
}
