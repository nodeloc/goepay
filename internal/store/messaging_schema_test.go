package store_test

import "github.com/nodeloc/goepay/internal/model"

// 迁移 0005（账户与触达）新增的表登记到「表 → 结构体」对照表，接受与 0001 相同的一致性校验。
func init() {
	tableModels["sms_logs"] = model.SMSLog{}
	tableModels["merchant_identities"] = model.MerchantIdentity{}
	tableModels["notice_receivers"] = model.NoticeReceiver{}
	tableModels["notice_subscriptions"] = model.NoticeSubscription{}
	tableModels["notice_templates"] = model.NoticeTemplate{}
	tableModels["notice_events"] = model.NoticeEvent{}
	tableModels["notice_deliveries"] = model.NoticeDelivery{}
	tableModels["notice_state"] = model.NoticeState{}
}
