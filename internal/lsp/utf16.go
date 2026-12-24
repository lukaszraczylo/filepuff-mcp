package lsp

import "unicode/utf8"

// ByteColToUTF16 converts a 1-indexed byte column in line to the 1-indexed
// UTF-16 code unit column that LSP positions use. Columns past the end clamp
// to the end of the line.
func ByteColToUTF16(line string, col int) int {
	if col <= 1 {
		return max(col, 1)
	}
	end := min(col-1, len(line))
	units := 0
	for i := 0; i < end; {
		r, size := utf8.DecodeRuneInString(line[i:])
		units += utf16Len(r)
		i += size
	}
	return units + 1 + max(col-1-len(line), 0)
}

// UTF16ToByteCol converts a 1-indexed UTF-16 code unit column to the 1-indexed
// byte column in line. Columns past the end clamp to the end of the line.
func UTF16ToByteCol(line string, col int) int {
	if col <= 1 {
		return max(col, 1)
	}
	want := col - 1
	units := 0
	i := 0
	for i < len(line) && units < want {
		r, size := utf8.DecodeRuneInString(line[i:])
		units += utf16Len(r)
		i += size
	}
	return i + 1 + max(want-units, 0)
}

func utf16Len(r rune) int {
	if r >= 0x10000 {
		return 2
	}
	return 1
}
