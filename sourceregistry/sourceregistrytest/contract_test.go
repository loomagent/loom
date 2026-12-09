package sourceregistrytest_test

import (
	"testing"

	"github.com/loomagent/loom/sourceregistry"
	"github.com/loomagent/loom/sourceregistry/sourceregistrytest"
)

func TestMemoryStoreContract(t *testing.T) {
	t.Parallel()

	sourceregistrytest.TestStore(t, func(*testing.T) sourceregistry.Store {
		return sourceregistry.NewMemoryStore()
	})
}
