package notice_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/notice"
	"github.com/nodeloc/goepay/internal/testutil"
)

// TestMerchantEmailReceiverOwnedOnly：商户的邮件接收地址只能是其登录邮箱（不能借平台发信账号给任意地址发信）；
// SMTP 原始错误不回显给商户，平台级接收地址保留详细原因。
func TestMerchantEmailReceiverOwnedOnly(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	e.setEmail(m.ID, "owner@example.com")

	// 任意地址被拒绝
	_, err := e.svc.CreateReceiver(e.ctx, m.ID, notice.ReceiverInput{Kind: model.NoticeEmail, Name: "x", ReceiverConfig: notice.ReceiverConfig{Email: "victim@example.net"}})
	var be *model.BizError
	if !errors.As(err, &be) || be.Code != 422 || !strings.Contains(be.Msg, "登录邮箱") {
		t.Fatalf("向非登录邮箱添加接收地址应被拒绝：%v", err)
	}
	// 留空取登录邮箱；大小写不同视为同一地址
	r := e.receiver(m.ID, notice.ReceiverInput{Kind: model.NoticeEmail, Name: "自己"})
	r2 := e.receiver(m.ID, notice.ReceiverInput{Kind: model.NoticeEmail, Name: "自己2", ReceiverConfig: notice.ReceiverConfig{Email: "Owner@Example.com"}})
	// 改名不受影响；改成其它地址被拒绝
	if _, err := e.svc.UpdateReceiver(e.ctx, m.ID, r.ID, notice.ReceiverInput{Name: "改名"}); err != nil {
		t.Fatalf("只改名应允许：%v", err)
	}
	if _, err := e.svc.UpdateReceiver(e.ctx, m.ID, r2.ID, notice.ReceiverInput{Name: "x", ReceiverConfig: notice.ReceiverConfig{Email: "victim@example.net"}}); err == nil {
		t.Fatal("把接收地址改为非登录邮箱应被拒绝")
	}
	// 没有登录邮箱的商户不能添加邮件接收地址
	bare := testutil.NewMerchant(t, e.a.Pool)
	if _, err := e.svc.CreateReceiver(e.ctx, bare.ID, notice.ReceiverInput{Kind: model.NoticeEmail, Name: "x", ReceiverConfig: notice.ReceiverConfig{Email: "victim@example.net"}}); err == nil {
		t.Fatal("未绑定登录邮箱时应拒绝")
	}
	// 平台级接收地址不受限制
	pr := e.receiver(0, notice.ReceiverInput{Kind: model.NoticeEmail, Name: "运维", ReceiverConfig: notice.ReceiverConfig{Email: "ops@example.org"}})

	// SMTP 失败：商户只看到通用提示，不含发信服务器细节；平台级保留原因
	e.mail.fail = errors.New("dial tcp 192.0.2.25:25: connection refused")
	res, err := e.svc.TestReceiver(e.ctx, m.ID, r.ID)
	if err != nil || res.OK || strings.Contains(res.Error, "192.0.2.25") || !strings.Contains(res.Error, "邮件发送失败") {
		t.Fatalf("商户测试发送失败原因不应含 SMTP 细节：%+v %v", res, err)
	}
	if list, _ := e.svc.Receivers(e.ctx, m.ID); len(list) == 0 || strings.Contains(list[len(list)-1].LastError+list[0].LastError, "192.0.2.25") {
		t.Fatalf("接收地址的最近错误不应含 SMTP 细节：%+v", list)
	}
	res, err = e.svc.TestReceiver(e.ctx, 0, pr.ID)
	if err != nil || res.OK || !strings.Contains(res.Error, "192.0.2.25") {
		t.Fatalf("平台级测试发送应保留失败原因：%+v %v", res, err)
	}
}
