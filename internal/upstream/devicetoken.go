// devicetoken.go 国内版（workbuddy）的 X-Device-Token 存取口径。
//
// 背景：上游要求每次对话带腾讯图灵盾设备令牌 X-Device-Token，否则会话会被风控
// 逐步收紧直至吊销（12153）。token 是**设备级**凭证（真机指纹签发，不含 uid），
// 绑定发生在上游登录时（会话↔设备），因此整渠道共用一条（owner 12-30 令，
// 取代此前的每账号 Extra 存储方案）。
//
// 存取：
//
//	Client.DevToken（*devtoken.Store）—— 渠道级唯一真源，chat 门禁、refresh、
//	登录请求都从这里取；由 server 的推送端点写入（可落盘）。
package upstream

import "wild-work/internal/devtoken"

// DevTokenKey 是渠道级令牌文件名后缀（data/device-token-<channel>.json）。
// 由 main 接线；包内不感知路径。
var _ = devtoken.Store{} // 保持对 devtoken 的直接依赖（字段类型见 client.go）
