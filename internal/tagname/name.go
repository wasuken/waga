package tagname

import "strings"

// Clean は前後の空白を取り除き、連続する空白を一つにまとめる。
func Clean(name string) string {
	return strings.Join(strings.Fields(name), " ")
}

// Key はタグ名と別名を大文字小文字に関係なく比較するためのキーを返す。
func Key(name string) string {
	return strings.ToLower(Clean(name))
}
