package enrich

import (
	"os"
	"testing"

	"github.com/mkornfeld/tenor/db"
)

func TestMain(m *testing.M) {
	db.SuffixTestDatabase("enrich")
	os.Exit(m.Run())
}
