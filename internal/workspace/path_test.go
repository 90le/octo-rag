package workspace

import "testing"

func TestPersistentPath(t *testing.T) {
	for _, rel := range []string{"notes/report-2026.md", "目录/文件.txt", "CON12.txt"} {
		if !IsSafePersistentPath(rel) {
			t.Errorf("rejected %q", rel)
		}
	}
	for _, rel := range []string{"", "/tmp/x", "a/../b", "a/.git/b", "nUl.txt", "dir /x", "dir./x", "name:here", "a|b", "a\nb", "e\u0301"} {
		if IsSafePersistentPath(rel) {
			t.Errorf("accepted %q", rel)
		}
	}
}
