package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const MaxTencentHotwords = 100

var ErrInvalidHotwords = errors.New("语音输入热词格式有误")

// TencentHotwordList returns the validated, deduplicated value for hotword_list.
// The first occurrence fixes the order; the last occurrence supplies the weight.
func TencentHotwordList(input string) (string, error) {
	if !utf8.ValidString(input) {
		return "", fmt.Errorf("%w：请使用有效的文字和数字", ErrInvalidHotwords)
	}
	entries := make([]string, 0)
	positions := make(map[string]int)
	for _, raw := range strings.FieldsFunc(input, func(r rune) bool { return r == '\n' || r == '\r' || r == ',' || r == '，' }) {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "|")
		word := strings.TrimSpace(parts[0])
		count, han := 0, 0
		for _, r := range word {
			count++
			if unicode.Is(unicode.Ideographic, r) {
				han++
			}
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				return "", fmt.Errorf("%w：每词只支持文字和数字，最多 30 个字符，其中汉字最多 10 个", ErrInvalidHotwords)
			}
		}
		if count == 0 || count > 30 || han > 10 {
			return "", fmt.Errorf("%w：每词只支持文字和数字，最多 30 个字符，其中汉字最多 10 个", ErrInvalidHotwords)
		}
		weight := 5
		if len(parts) != 1 {
			if len(parts) != 2 {
				return "", fmt.Errorf("%w：权重需为 1–11 的整数，例如：腾讯云|10", ErrInvalidHotwords)
			}
			var err error
			weight, err = strconv.Atoi(strings.TrimSpace(parts[1]))
			if err != nil || weight < 1 || weight > 11 {
				return "", fmt.Errorf("%w：权重需为 1–11 的整数，例如：腾讯云|10", ErrInvalidHotwords)
			}
		}
		entry := word + "|" + strconv.Itoa(weight)
		if index, ok := positions[word]; ok {
			entries[index] = entry
		} else {
			if len(entries) == MaxTencentHotwords {
				return "", fmt.Errorf("%w：最多支持 %d 个不同的热词", ErrInvalidHotwords, MaxTencentHotwords)
			}
			positions[word] = len(entries)
			entries = append(entries, entry)
		}
	}
	return strings.Join(entries, ","), nil
}
