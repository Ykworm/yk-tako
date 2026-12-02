package runengine

import (
	"os"
	"testing"

	"yk-tako-eino/internal/testpg"
)

func TestMain(m *testing.M) {
	testpg.SweepStale(testPGAdminDSN, testpg.DefaultMaxAge)
	os.Exit(m.Run())
}
