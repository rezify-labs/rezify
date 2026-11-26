package members

import "testing"

// Argon2id cost per sign-in, which bounds sign-ins per process (4 hashes at a time).
func BenchmarkCheckPassword(b *testing.B) {
	h, _ := HashPassword("correct horse battery")
	for b.Loop() {
		CheckPassword(h, "correct horse battery")
	}
}

func BenchmarkCheckPasswordParallel4(b *testing.B) {
	h, _ := HashPassword("correct horse battery")
	b.SetParallelism(1)
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			CheckPassword(h, "correct horse battery")
		}
	})
}
