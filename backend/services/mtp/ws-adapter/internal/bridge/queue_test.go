package bridge

import (
	"sync"
	"testing"

	"github.com/OktopUSP/oktopus/backend/services/mtp/ws-adapter/internal/config"
)

// the new-device map is created in NewBridge and only used under its mutex
func TestNewDeviceQueueCreated(t *testing.T) {
	b := NewBridge(nil, nil, nil, config.Ws{}, nil)
	if b.NewDeviceQueue == nil || b.NewDevQMutex == nil {
		t.Fatal("NewDeviceQueue/NewDevQMutex not created")
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				b.NewDevQMutex.Lock()
				b.NewDeviceQueue["x"] = ""
				_, _ = b.NewDeviceQueue["x"]
				delete(b.NewDeviceQueue, "x")
				b.NewDevQMutex.Unlock()
			}
		}()
	}
	wg.Wait()
}
