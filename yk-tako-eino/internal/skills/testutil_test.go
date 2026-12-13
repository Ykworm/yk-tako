package skills

// fakeCounter 是 TokenCounter 测试替身（与内核 compact_test 同形）。
type fakeCounter struct{ f func(string) int }

func (c fakeCounter) Count(s string) int {
	if c.f != nil {
		return c.f(s)
	}
	return len(s)
}
