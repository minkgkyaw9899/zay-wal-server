// Package mail turns auth events into emails. Plain text only. Translations
// for my and vi need a native speaker review before real users.
package mail

import (
	"fmt"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/port"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/mailer"
)

type Mail struct{ q *mailer.Queue }

func New(q *mailer.Queue) *Mail { return &Mail{q: q} }

var _ port.Mailer = (*Mail)(nil)

type text struct{ subject, body string }

// Format verbs: OTP bodies take (code, duration text). Subjects and "already" bodies take none.
var otpText = map[domain.Language]map[domain.Purpose]text{
	domain.LangEn: {
		domain.PurposeRegister: {"Your ZayWal verification code",
			"Your ZayWal code is %s.\n\nIt expires in %s. If you did not ask for it, ignore this email.\n\nNever share this code with anyone.\n"},
		domain.PurposeReset: {"Reset your ZayWal password",
			"Your ZayWal password reset code is %s.\n\nIt expires in %s. If you did not ask for it, ignore this email and your password stays the same.\n\nNever share this code with anyone.\n"},
	},
	domain.LangMy: {
		domain.PurposeRegister: {"ZayWal အတည်ပြုကုဒ်",
			"သင်၏ ZayWal ကုဒ်မှာ %s ဖြစ်ပါသည်။\n\nဤကုဒ်သည် %s အတွင်း သက်တမ်းကုန်ပါမည်။ သင်မတောင်းဆိုခဲ့ပါက ဤအီးမေးလ်ကို လျစ်လျူရှုပါ။\n\nဤကုဒ်ကို မည်သူ့ကိုမျှ မပေးပါနှင့်။\n"},
		domain.PurposeReset: {"ZayWal စကားဝှက် ပြန်လည်သတ်မှတ်ရန်",
			"သင်၏ ZayWal စကားဝှက် ပြန်လည်သတ်မှတ်ရန် ကုဒ်မှာ %s ဖြစ်ပါသည်။\n\nဤကုဒ်သည် %s အတွင်း သက်တမ်းကုန်ပါမည်။ သင်မတောင်းဆိုခဲ့ပါက ဤအီးမေးလ်ကို လျစ်လျူရှုပါ၊ သင့်စကားဝှက် မပြောင်းလဲပါ။\n\nဤကုဒ်ကို မည်သူ့ကိုမျှ မပေးပါနှင့်။\n"},
	},
	domain.LangVi: {
		domain.PurposeRegister: {"Mã xác minh ZayWal của bạn",
			"Mã ZayWal của bạn là %s.\n\nMã hết hạn sau %s. Nếu bạn không yêu cầu, hãy bỏ qua email này.\n\nKhông chia sẻ mã này với bất kỳ ai.\n"},
		domain.PurposeReset: {"Đặt lại mật khẩu ZayWal",
			"Mã đặt lại mật khẩu ZayWal của bạn là %s.\n\nMã hết hạn sau %s. Nếu bạn không yêu cầu, hãy bỏ qua email này, mật khẩu của bạn không thay đổi.\n\nKhông chia sẻ mã này với bất kỳ ai.\n"},
	},
}

var alreadyText = map[domain.Language]text{
	domain.LangEn: {"You already have a ZayWal account",
		"Someone tried to create a ZayWal account with this email address. You already have one, so just sign in. If you forgot your password, choose Forgot password in the app. If this was not you, ignore this email.\n"},
	domain.LangMy: {"သင့်တွင် ZayWal အကောင့် ရှိပြီးသားဖြစ်ပါသည်",
		"ဤအီးမေးလ်ဖြင့် ZayWal အကောင့်အသစ် ဖွင့်ရန် ကြိုးစားမှုတစ်ခု ရှိခဲ့သည်။ သင့်တွင် အကောင့်ရှိပြီးဖြစ်သဖြင့် ဝင်ရောက်နိုင်ပါသည်။ စကားဝှက်မေ့ပါက အက်ပ်ရှိ စကားဝှက်မေ့နေပါသလား ကို အသုံးပြုပါ။ သင်မဟုတ်ပါက ဤအီးမေးလ်ကို လျစ်လျူရှုပါ။\n"},
	domain.LangVi: {"Bạn đã có tài khoản ZayWal",
		"Có người vừa thử tạo tài khoản ZayWal bằng địa chỉ email này. Bạn đã có tài khoản, hãy đăng nhập. Nếu quên mật khẩu, hãy chọn Quên mật khẩu trong ứng dụng. Nếu không phải bạn, hãy bỏ qua email này.\n"},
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
	m.q.Enqueue(mailer.Message{To: to, Subject: t.subject, Body: fmt.Sprintf(t.body, code, durationText(lang, ttl))})
}

func (m *Mail) SendAlreadyRegistered(to string, lang domain.Language) {
	t := alreadyText[pick(lang)]
	m.q.Enqueue(mailer.Message{To: to, Subject: t.subject, Body: t.body})
}
