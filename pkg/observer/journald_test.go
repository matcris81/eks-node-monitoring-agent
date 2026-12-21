//go:build linux

package observer_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/aws/eks-node-monitoring-agent/api/monitor/resource"
	"github.com/aws/eks-node-monitoring-agent/pkg/observer"
)

func TestJournalObserver_OpenAndClose(t *testing.T) {
	ctx, cancel := context.WithCancel(context.TODO())
	cancel()
	// Use the constructor to create a journal observer. The cancelled context
	// ensures Init returns immediately without following a real journal.
	obs, err := observer.ObserverConstructorMap[resource.ResourceTypeJournal]([]resource.Part{"test-service"})
	assert.NoError(t, err)
	assert.NoError(t, obs.Init(ctx))
}
