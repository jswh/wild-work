// devicetoken.go workbuddyai 的 X-Device-Token 读写口径（12-28 新增）。
//
// 背景：上游要求每次对话带腾讯图灵盾设备令牌 X-Device-Token，否则约 20 次请求后
// 401 且 refresh token 被吊销（12153，需重登）。token 由 owner 侧真实客户端生成，
// 有效期只有 5–10 分钟（社区口径 3–4 分钟要刷一次）⇒ **过期 token 等于没有 token**：
// 拿过期值去请求，上游可能按「无有效设备证明」处置，风险是账号被吊销。
//
// 因此这里同时存两个键：
//
//	device_token           —— token 本体；
//	device_token_expires_at —— 过期时刻（Unix 秒）。缺失时按「未知过期时间」处理，
//	  即照旧发出（兼容手工写入、无法获知 ttl 的场景）。
package workbuddyai

import (
	"strconv"
	"time"

	"wild-work/internal/auth"
)

// ExtraDeviceToken 是账号凭据里存 token 的键。
const ExtraDeviceToken = "device_token"

// ExtraDeviceTokenExpiresAt 是账号凭据里存过期时刻的键（Unix 秒）。
const ExtraDeviceTokenExpiresAt = "device_token_expires_at"

// deviceTokenOf 返回该账号当前**可用**的 device token：
//   - 没有 token ⇒ ""；
//   - 有 token 但已过期 ⇒ ""（过期即不可用，不发出去）；
//   - 有 token 且无过期信息 ⇒ 原样返回（未知过期时间按有效处理）。
//
// 读走 ExtraSnapshot（锁内）：PUT /settings/device-token 端点会并发改同一张 map，
// 裸读 a.Extra[...] 会触发 "concurrent map read and map write" fatal error
// （Go 的 map 并发写是致命错误，不可 recover ⇒ 整个进程死）。
func deviceTokenOf(a *auth.Auth) string {
	if a == nil {
		return ""
	}
	snap := a.ExtraSnapshot(ExtraDeviceToken, ExtraDeviceTokenExpiresAt)
	tok := snap[ExtraDeviceToken]
	if tok == "" {
		return ""
	}
	raw := snap[ExtraDeviceTokenExpiresAt]
	if raw == "" {
		return tok // 无过期信息：按有效处理（兼容手工写入）
	}
	exp, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || exp <= 0 {
		return tok // 过期时间不可解析：按有效处理，不因脏数据把渠道打死
	}
	if time.Now().Unix() >= exp {
		return "" // 已过期：按「缺 token」处理（渠道级不可用 ⇒ 走降级链）
	}
	return tok
}

// DeviceTokenOf 导出给 server 包（PUT /settings/device-token 端点写完要回读确认）。
func DeviceTokenOf(a *auth.Auth) string { return deviceTokenOf(a) }
