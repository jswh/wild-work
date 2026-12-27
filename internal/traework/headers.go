package traework

import (
	"fmt"
	"net/http"

	"wild-work/internal/auth"
)

const clientUA = "Trae/" + IdeVersion

func SOLOHeaders(req *http.Request, a *auth.Auth, stream bool) {
	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Set("User-Agent", clientUA)
	at := a.JWT()
	req.Header.Set("Authorization", "Cloud-IDE-JWT "+at)
	req.Header.Set("X-Cloudide-Token", at)
	req.Header.Set("X-Ide-Token", at)
	if a.UID != "" {
		req.Header.Set("X-Uid", a.UID)
	}
	req.Header.Set("X-App-Id", AppID)
	req.Header.Set("X-App-Version", "default")
	req.Header.Set("X-Ide-Version", IdeVersion)
	req.Header.Set("X-Ide-Version-Code", IdeVersionCode)
	req.Header.Set("X-App-Version-Code", IdeVersionCode)
	req.Header.Set("X-Ide-Version-Type", "stable")
	req.Header.Set("X-Device-Type", "windows")
	req.Header.Set("X-OS-Version", OSVersion)
	req.Header.Set("X-Device-Brand", DeviceBrand)
	req.Header.Set("Request-Traffic-Type", "prod")
	if a.MachineID != "" {
		req.Header.Set("X-Machine-Id", a.MachineID)
	}
	if a.DeviceID != "" {
		req.Header.Set("x-device-id", a.DeviceID)
	}
}

// AgentTaskHeaders 在 SOLOHeaders（设备/账号身份头全量继承）之上覆盖官方桌面客户端
// 3.4.x 头，并附加密请求头与 SDK 校验头（X-Helios/X-Medusa）。
//
// 门槛①（2026-12-26 起）：X-Helios 与 X-Medusa 必须同时存在且非空，缺任一或空串
// 均被网关 403 access_rejected [U002] 拒绝（进入模型之前就拒，非凭证问题）。
// 上游只校验「存在且非空」；形状 1:<trace>:<span> / m<trace前缀> 来自 magpie
// 实测值，与 X-Custom-Trace-Id 同源生成。
func AgentTaskHeaders(req *http.Request, a *auth.Auth, pin, at string) {
	SOLOHeaders(req, a, true)
	trace := randHex(16)
	span := randHex(8)
	req.Header.Set("User-Agent", "TraeClient/TTNet")
	req.Header.Set("App-Version", V3ClientVersion)
	req.Header.Set("X-App-Version", V3ClientVersion)
	req.Header.Set("X-Ide-Version", V3ClientVersion)
	req.Header.Set("X-Ide-Version-Code", V3ClientCode)
	req.Header.Set("X-App-Version-Code", V3ClientCode)
	req.Header.Set("X-Ide-Version-Type", "stable")
	req.Header.Set("X-Plugin-Channel", "stable_cn")
	req.Header.Set("Package-Type", "stable_cn")
	req.Header.Set("X-Device-Type", "windows")
	req.Header.Set("X-Device-Cpu", "Intel")
	req.Header.Set("X-OS-Version", "Windows 11 Pro")
	req.Header.Set("X-Device-Brand", "All%20Series")
	req.Header.Set("X-User-Region", "CN")
	req.Header.Set("X-Harness", "1")
	req.Header.Set("X-Bridge-Transport", "aha")
	req.Header.Set("X-Agent-Host-Type", "0")
	req.Header.Set("X-Lgw-Req-Sdk-Type", "3")
	req.Header.Set("X-Helios", "1:"+trace+":"+span)
	req.Header.Set("X-Medusa", "m"+trace[:16])
	req.Header.Set("X-Custom-Trace-Id", trace)
	req.Header.Set("Traceparent", fmt.Sprintf("00-%s-%s-01", trace, span))
	req.Header.Set("X-Request-Pin", pin)
	req.Header.Set("X-Requested-At", at)
}

func UgHeaders(req *http.Request, a *auth.Auth) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", clientUA)
	req.Header.Set("Authorization", "Cloud-IDE-JWT "+a.JWT())
	req.Header.Set("X-User-Region", "CN")
	// 设备指纹头（官方客户端 bb() 注入；UG 签到/积分接口校验，缺任一环节会以 9074 拒绝）
	req.Header.Set("x-device-brand", DeviceBrand)
	req.Header.Set("x-device-type", "windows")
	req.Header.Set("x-os-version", OSVersion)
	req.Header.Set("x-app-version", IdeVersion)
	if a.DeviceID != "" {
		req.Header.Set("x-device-id", a.DeviceID) // 小写 key，值须为账号真实注册设备 ID
	}
}

func OAuthHeaders(req *http.Request) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", clientUA)
}
