package geoip

import "testing"

func TestLookup(t *testing.T) {
	cases := []struct {
		ip   string
		want string
	}{
		{"1.0.1.0", "福建省"},
		{"114.114.114.114", "江苏省"},
		{"223.5.5.5", "浙江省"},
		{"8.8.8.8", "United States"},
		{"2400:3200::1", "浙江省"},
		{"240e:4b:4000::1", "北京市"},
		{"127.0.0.1", "本地/内网"},
		{"192.168.1.1", "本地/内网"},
		{"not-an-ip", "未知"},
	}
	for _, c := range cases {
		if got := Lookup(c.ip); got != c.want {
			t.Errorf("Lookup(%q) = %q, want %q", c.ip, got, c.want)
		}
	}
}
