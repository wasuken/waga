package urlnorm

import "testing"

func TestNormalize(t *testing.T) {
	for _, tt := range []struct {
		input string
		want  string
	}{
		{"HTTPS://Example.COM:443/a/b/?utm_source=x&b=2&a=1#frag", "https://example.com/a/b?a=1&b=2"},
		{"https://example.com/", "https://example.com/"},
		{"https://example.com/a?fbclid=abc", "https://example.com/a"},
		{"https://example.com/%7Euser/%e3%81%82", "https://example.com/~user/%E3%81%82"},
		{"https://b.hatena.ne.jp/entry/s/example.com/post/1", "https://example.com/post/1"},
		{"https://b.hatena.ne.jp/entry/example.com/post/1", "http://example.com/post/1"},
		{"https://b.hatena.ne.jp/entry/%73/Example.COM/post%2f1/?b=2&a=1#x", "https://example.com/post%2F1?a=1&b=2"},
		{"https://b.hatena.ne.jp/entrylist", "https://b.hatena.ne.jp/entrylist"},
		{"http://[2001:DB8::1]:80//", "http://[2001:db8::1]/"},
		{"https://example.com:80/a%2f?x=%26%3d&x=%7e&y=a+b", "https://example.com:80/a%2F?x=%26%3D&x=~&y=a+b"},
		{"https://example.com/a?UTM_X=1&%67clid=2&ref=3&ref_src=4&mc_cid=5&mc_eid=6&source=twitter&source=documentation", "https://example.com/a?source=documentation"},
		{"https://example.com/a?source=partner&source=community&source=&referral=keep&flag", "https://example.com/a?flag&referral=keep&source=partner&source=community&source="},
		{"ftp://example.com/a", ""},
		{"https:///a", ""},
		{"https://:443/a", ""},
		{"https://example.com/a?key=%ZZ", ""},
		{"", ""},
	} {
		t.Run(tt.input, func(t *testing.T) {
			got, err := Normalize(tt.input)
			if tt.want == "" {
				if err == nil {
					t.Fatalf("Normalize = %q、エラーを期待", got)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("Normalize = %q, %v、期待値 %q", got, err, tt.want)
			}
			again, err := Normalize(got)
			if err != nil || again != got {
				t.Fatalf("再正規化 = %q, %v、期待値 %q", again, err, got)
			}
		})
	}
}
