package store

import "testing"

func TestSMBFullUsesShareRelativeBackslashPaths(t *testing.T) {
	cases := []struct {
		sub  string
		in   string
		want string
	}{
		{"", "/", ""},
		{"", "", ""},
		{"", "/目录", "目录"},
		{"", "/目录/子目录/", "目录\\子目录"},
		{"", "目录/子目录", "目录\\子目录"},
		{"media", "/", "media"},
		{"media/", "/目录", "media\\目录"},
		{"/media/sub/", "/", "media\\sub"},
		{"/media/sub/", "/a/b/", "media\\sub\\a\\b"},
	}
	for _, tc := range cases {
		b := &SMBBackend{sub: tc.sub}
		got := b.full(tc.in)
		if got != tc.want {
			t.Errorf("SMBBackend{sub:%q}.full(%q) = %q, want %q", tc.sub, tc.in, got, tc.want)
		}
		if len(got) > 0 && got[0] == '\\' {
			t.Errorf("SMBBackend{sub:%q}.full(%q) = %q has forbidden leading backslash", tc.sub, tc.in, got)
		}
	}
}

func TestNewSMBTrimsSubDirectorySlashes(t *testing.T) {
	b := NewSMB("id", "name", "host", "/share/", "/media/sub/", "", "user", "pass")
	if b.share != "share" {
		t.Errorf("share = %q, want share", b.share)
	}
	if b.sub != "media/sub" {
		t.Errorf("sub = %q, want media/sub", b.sub)
	}
	if got := b.full("/目录"); got != "media\\sub\\目录" {
		t.Errorf("full(/目录) = %q, want media\\sub\\目录", got)
	}
}
