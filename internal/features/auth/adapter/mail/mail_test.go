package mail

import (
	"strings"
	"testing"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/domain"
)

func TestRenderHasCodeAndNoRemoteContent(t *testing.T) {
	for _, l := range []domain.Language{domain.LangEn, domain.LangMy, domain.LangVi} {
		for _, p := range []domain.Purpose{domain.PurposeRegister, domain.PurposeReset} {
			o := otpText[l][p]
			h := render(l, o.subject, o.lead, "123456", []string{o.expiry, o.ignore}, o.warn)
			if !strings.Contains(h, "123456") || !strings.Contains(h, `lang="`+string(l)+`"`) {
				t.Fatalf("%s/%s: code or lang missing", l, p)
			}
			for _, bad := range []string{"http://", "https://", "<img", "<script", "—"} {
				if strings.Contains(h, bad) {
					t.Fatalf("%s/%s: html contains %q", l, p, bad)
				}
			}
		}
	}
}

func TestRenderEscapesDynamicText(t *testing.T) {
	h := render(domain.LangEn, "<b>x</b>", `"><script>alert(1)</script>`, "<i>1</i>", []string{"<u>n</u>"}, "<s>w</s>")
	for _, bad := range []string{"<b>x</b>", "<script>alert", "<i>1</i>", "<u>n</u>", "<s>w</s>"} {
		if strings.Contains(h, bad) {
			t.Fatalf("unescaped %q", bad)
		}
	}
}

func TestNoticeMailHasNoCodeBox(t *testing.T) {
	a := alreadyText[domain.LangEn]
	if strings.Contains(render(domain.LangEn, a.subject, a.body, "", nil, ""), `letter-spacing:10px`) {
		t.Fatal("unexpected code box")
	}
}
