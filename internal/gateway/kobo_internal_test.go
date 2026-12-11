package gateway

import "testing"

func TestKoboText(t *testing.T) {
	if got := koboText("A\x01B\u0085C\nD\x7fE é"); got != "A B C D E é" {
		t.Errorf("%q", got)
	}
}
