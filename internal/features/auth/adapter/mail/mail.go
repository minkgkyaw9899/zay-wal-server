// Package mail turns auth events into emails. Each mail has a plain text part and a styled HTML
// part (multipart/alternative). The HTML is table based with inline styles, loads no remote
// images or fonts (no tracking, nothing blocked by mail clients) and follows dark mode.
// Translations for my and vi need a native speaker review before real users.
package mail

import (
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/port"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/mailer"
)

type Mail struct{ q *mailer.Queue }

func New(q *mailer.Queue) *Mail { return &Mail{q: q} }

var _ port.Mailer = (*Mail)(nil)

// otp is one code mail. expiry takes one %s (duration text). subject doubles as the heading.
type otp struct{ subject, lead, expiry, ignore, warn string }

var otpText = map[domain.Language]map[domain.Purpose]otp{
	domain.LangEn: {
		domain.PurposeRegister: {"Verify your email",
			"Use this code to finish creating your ZayWal account.",
			"This code expires in %s.",
			"If you did not ask for it, you can safely ignore this email.",
			"Never share this code with anyone. ZayWal will never ask you for it."},
		domain.PurposeReset: {"Reset your password",
			"Use this code to reset your ZayWal password.",
			"This code expires in %s.",
			"If you did not ask for it, ignore this email and your password stays the same.",
			"Never share this code with anyone. ZayWal will never ask you for it."},
	},
	domain.LangMy: {
		domain.PurposeRegister: {"ZayWal အတည်ပြုကုဒ်",
			"သင်၏ ZayWal အတည်ပြုကုဒ်မှာ အောက်ပါအတိုင်း ဖြစ်ပါသည်။",
			"ဤကုဒ်သည် %s အတွင်း သက်တမ်းကုန်ပါမည်။",
			"သင်မတောင်းဆိုခဲ့ပါက ဤအီးမေးလ်ကို လျစ်လျူရှုပါ။",
			"ဤကုဒ်ကို မည်သူ့ကိုမျှ မပေးပါနှင့်။"},
		domain.PurposeReset: {"ZayWal စကားဝှက် ပြန်လည်သတ်မှတ်ရန်",
			"သင်၏ ZayWal စကားဝှက် ပြန်လည်သတ်မှတ်ရန် ကုဒ်မှာ အောက်ပါအတိုင်း ဖြစ်ပါသည်။",
			"ဤကုဒ်သည် %s အတွင်း သက်တမ်းကုန်ပါမည်။",
			"သင်မတောင်းဆိုခဲ့ပါက ဤအီးမေးလ်ကို လျစ်လျူရှုပါ၊ သင့်စကားဝှက် မပြောင်းလဲပါ။",
			"ဤကုဒ်ကို မည်သူ့ကိုမျှ မပေးပါနှင့်။"},
	},
	domain.LangVi: {
		domain.PurposeRegister: {"Xác minh email của bạn",
			"Dùng mã này để hoàn tất việc tạo tài khoản ZayWal của bạn.",
			"Mã hết hạn sau %s.",
			"Nếu bạn không yêu cầu, hãy bỏ qua email này.",
			"Không chia sẻ mã này với bất kỳ ai. ZayWal sẽ không bao giờ hỏi mã của bạn."},
		domain.PurposeReset: {"Đặt lại mật khẩu",
			"Dùng mã này để đặt lại mật khẩu ZayWal của bạn.",
			"Mã hết hạn sau %s.",
			"Nếu bạn không yêu cầu, hãy bỏ qua email này, mật khẩu của bạn không thay đổi.",
			"Không chia sẻ mã này với bất kỳ ai. ZayWal sẽ không bao giờ hỏi mã của bạn."},
	},
}

type notice struct{ subject, body string }

var alreadyText = map[domain.Language]notice{
	domain.LangEn: {"You already have a ZayWal account",
		"Someone tried to create a ZayWal account with this email address. You already have one, so just sign in. If you forgot your password, choose Forgot password in the app. If this was not you, ignore this email."},
	domain.LangMy: {"သင့်တွင် ZayWal အကောင့် ရှိပြီးသားဖြစ်ပါသည်",
		"ဤအီးမေးလ်ဖြင့် ZayWal အကောင့်အသစ် ဖွင့်ရန် ကြိုးစားမှုတစ်ခု ရှိခဲ့သည်။ သင့်တွင် အကောင့်ရှိပြီးဖြစ်သဖြင့် ဝင်ရောက်နိုင်ပါသည်။ စကားဝှက်မေ့ပါက အက်ပ်ရှိ စကားဝှက်မေ့နေပါသလား ကို အသုံးပြုပါ။ သင်မဟုတ်ပါက ဤအီးမေးလ်ကို လျစ်လျူရှုပါ။"},
	domain.LangVi: {"Bạn đã có tài khoản ZayWal",
		"Có người vừa thử tạo tài khoản ZayWal bằng địa chỉ email này. Bạn đã có tài khoản, hãy đăng nhập. Nếu quên mật khẩu, hãy chọn Quên mật khẩu trong ứng dụng. Nếu không phải bạn, hãy bỏ qua email này."},
}

var footerText = map[domain.Language]string{
	domain.LangEn: "This is an automated message. Please do not reply.",
	domain.LangMy: "ဤသည်မှာ အလိုအလျောက် ပို့သော မက်ဆေ့ချ် ဖြစ်ပါသည်။ ပြန်မဖြေပါနှင့်။",
	domain.LangVi: "Đây là email tự động. Vui lòng không trả lời.",
}

func durationText(l domain.Language, d time.Duration) string {
	secs := int(d.Seconds())
	n, unit := secs, "seconds"
	if secs%60 == 0 {
		n, unit = secs/60, "minutes"
		if n == 1 {
			unit = "minute"
		}
	} else if secs == 1 {
		unit = "second"
	}
	switch l {
	case domain.LangMy:
		if unit == "seconds" || unit == "second" {
			return fmt.Sprintf("%d စက္ကန့်", n)
		}
		return fmt.Sprintf("%d မိနစ်", n)
	case domain.LangVi:
		if unit == "seconds" || unit == "second" {
			return fmt.Sprintf("%d giây", n)
		}
		return fmt.Sprintf("%d phút", n)
	}
	return fmt.Sprintf("%d %s", n, unit)
}

func pick(l domain.Language) domain.Language {
	if _, ok := otpText[l]; ok {
		return l
	}
	return domain.LangEn
}

func (m *Mail) SendOTP(to string, lang domain.Language, p domain.Purpose, code string, ttl time.Duration) {
	lang = pick(lang)
	t := otpText[lang][p]
	expiry := fmt.Sprintf(t.expiry, durationText(lang, ttl))
	plain := strings.Join([]string{t.lead, "    " + code, expiry, t.ignore, t.warn}, "\n\n") + "\n"
	m.q.Enqueue(mailer.Message{To: to, Subject: t.subject, Body: plain,
		HTML: render(lang, t.subject, t.lead, code, []string{expiry, t.ignore}, t.warn)})
}

func (m *Mail) SendAlreadyRegistered(to string, lang domain.Language) {
	lang = pick(lang)
	t := alreadyText[lang]
	m.q.Enqueue(mailer.Message{To: to, Subject: t.subject, Body: t.body + "\n",
		HTML: render(lang, t.subject, t.body, "", nil, "")})
}

// Palette: deep teal brand, soft neutrals. Dark mode swaps the surfaces through the media query
// (supported by Apple Mail, iOS Mail, Outlook.com, Gmail app on some platforms). Clients that ignore
// it still get a readable light layout because every colour is also set inline.
const (
	fontStack = `-apple-system,BlinkMacSystemFont,'Segoe UI','Noto Sans Myanmar','Myanmar Text',Padauk,Roboto,'Helvetica Neue',Arial,sans-serif`
	monoStack = `'SF Mono',SFMono-Regular,Menlo,Consolas,'Liberation Mono',monospace`
)

// render builds the HTML part. Every dynamic value is escaped. code may be empty (notice mail).
func render(lang domain.Language, heading, lead, code string, notes []string, warn string) string {
	e := html.EscapeString
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><html lang="` + e(string(lang)) + `"><head><meta charset="utf-8">` +
		`<meta name="viewport" content="width=device-width,initial-scale=1">` +
		`<meta name="color-scheme" content="light dark"><meta name="supported-color-schemes" content="light dark">` +
		`<title>` + e(heading) + `</title>` +
		`<style>@media (prefers-color-scheme: dark){` +
		`.bg{background:#0b1210!important}.card{background:#14201d!important;border-color:#23352f!important}` +
		`.ink{color:#e8f1ee!important}.mute{color:#9db3ac!important}.codebox{background:#0f2a25!important;border-color:#1f4d44!important}` +
		`.code{color:#5eead4!important}.warn{background:#2a2410!important;color:#f3d98b!important}}` +
		`@media only screen and (max-width:520px){.card{border-radius:0!important}.pad{padding:28px 22px!important}.code{font-size:32px!important;letter-spacing:6px!important}}` +
		`</style></head>`)
	b.WriteString(`<body class="bg" style="margin:0;padding:0;background:#eef4f2;">`)
	// Preheader: the preview line in the inbox list. Hidden in the body.
	b.WriteString(`<div style="display:none;max-height:0;overflow:hidden;opacity:0;color:transparent;">` + e(lead) + `</div>`)
	b.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" class="bg" style="background:#eef4f2;"><tr><td align="center" style="padding:32px 12px;">`)
	b.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="max-width:520px;">`)

	// Brand mark: text only, no remote image.
	b.WriteString(`<tr><td align="center" style="padding:0 0 18px;font-family:` + fontStack + `;">` +
		`<table role="presentation" cellpadding="0" cellspacing="0" border="0"><tr>` +
		`<td align="center" valign="middle" style="width:36px;height:36px;background:#0f766e;border-radius:10px;color:#ffffff;font:700 18px/36px ` + fontStack + `;">Z</td>` +
		`<td style="padding-left:10px;font:700 20px/36px ` + fontStack + `;color:#0f766e;letter-spacing:.2px;" class="code">ZayWal</td>` +
		`</tr></table></td></tr>`)

	b.WriteString(`<tr><td class="card" style="background:#ffffff;border:1px solid #dce8e4;border-radius:16px;overflow:hidden;">`)
	b.WriteString(`<div style="height:6px;background:#0f766e;line-height:6px;font-size:0;">&nbsp;</div>`)
	b.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tr><td class="pad" style="padding:34px 36px 30px;font-family:` + fontStack + `;">`)
	b.WriteString(`<h1 class="ink" style="margin:0 0 12px;font:700 22px/1.35 ` + fontStack + `;color:#0f1f1b;">` + e(heading) + `</h1>`)
	b.WriteString(`<p class="ink" style="margin:0 0 ` + map[bool]string{true: "22px", false: "0"}[code != ""] + `;font:400 15px/1.65 ` + fontStack + `;color:#33423e;">` + e(lead) + `</p>`)
	if code != "" {
		b.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tr>` +
			`<td align="center" class="codebox" style="background:#ecfdf9;border:1px solid #b6e6dc;border-radius:12px;padding:20px 12px;">` +
			`<div class="code" style="font:700 36px/1.2 ` + monoStack + `;letter-spacing:10px;color:#0f766e;padding-left:10px;">` + e(code) + `</div></td></tr></table>`)
	}
	for _, n := range notes {
		b.WriteString(`<p class="mute" style="margin:18px 0 0;font:400 14px/1.6 ` + fontStack + `;color:#5b6f69;">` + e(n) + `</p>`)
	}
	if warn != "" {
		b.WriteString(`<div class="warn" style="margin-top:24px;padding:12px 14px;background:#fff7e0;border-radius:10px;font:500 13px/1.55 ` + fontStack + `;color:#7a5b00;">` + e(warn) + `</div>`)
	}
	b.WriteString(`</td></tr></table></td></tr>`)
	b.WriteString(`<tr><td align="center" class="mute" style="padding:20px 16px 0;font:400 12px/1.6 ` + fontStack + `;color:#7a8d87;">` + e(footerText[lang]) + `</td></tr>`)
	b.WriteString(`</table></td></tr></table></body></html>`)
	return b.String()
}
