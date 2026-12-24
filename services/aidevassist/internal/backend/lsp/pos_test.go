package lsp

import "testing"

func TestUTF16ColumnConversion(t *testing.T) {
	// "é" is 2 bytes and 1 UTF-16 unit; "😀" is 4 bytes and 2 units.
	line := "aé😀b"

	cases := []struct{ byteCol, utf16 int }{{0, 0}, {1, 1}, {3, 2}, {7, 4}, {8, 5}}
	for _, c := range cases {
		if got := UTF16Col(line, c.byteCol); got != c.utf16 {
			t.Errorf("UTF16Col(%d) = %d, want %d", c.byteCol, got, c.utf16)
		}
	}
}

func TestColumnsAreClamped(t *testing.T) {
	if got := UTF16Col("abc", 99); got != 3 {
		t.Errorf("UTF16Col past the end = %d, want 3", got)
	}

	if UTF16Col("abc", -1) != 0 {
		t.Error("negative columns must clamp to 0")
	}
}
