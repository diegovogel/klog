package store_test

import (
	"testing"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/storetest"
)

// TestStoretest runs the store conformance suite on the app's driver.
func TestStoretest(t *testing.T) { storetest.Run(t, sqlite.Default) }
