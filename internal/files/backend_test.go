// This file tests authorization leases around local backend execution.
package files

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestLocalBackendMutationHoldsInstanceLease prevents disable or access changes from returning during an authorized mutation.
func TestLocalBackendMutationHoldsInstanceLease(t *testing.T) {
	for _, change := range []string{"disable", "access"} {
		t.Run(change, func(t *testing.T) {
			ctx := context.Background()
			_, store, _, client, instanceID := newFilesClient(t, "full")
			tools, err := Tools(instanceID, "Files", "full")
			if err != nil {
				t.Fatal(err)
			}
			writeTool, ok := toolNamed(tools, OpWriteFile)
			if !ok {
				t.Fatal("write tool missing")
			}
			args := []byte(`{"name":"new.txt","text":"hello"}`)
			backend := &blockingTargetBackend{entered: make(chan struct{}), release: make(chan struct{})}
			capability := &operationCapability{
				client: client, tool: writeTool, args: args, backend: backend, instanceID: instanceID,
				request: BackendRequest{InstanceID: instanceID, Operation: OpWriteFile, Arguments: args},
			}
			mutationDone := make(chan error, 1)
			go func() {
				_, err := capability.Execute(ctx)
				mutationDone <- err
			}()
			select {
			case <-backend.entered:
			case err := <-mutationDone:
				t.Fatalf("mutation failed before backend execution: %v", err)
			case <-time.After(2 * time.Second):
				t.Fatal("local backend mutation did not start")
			}
			changeDone := make(chan error, 1)
			go func() {
				if change == "disable" {
					changeDone <- store.SetEnabled(ctx, instanceID, false)
				} else {
					changeDone <- store.SetAccess(ctx, instanceID, "read")
				}
			}()
			select {
			case err := <-changeDone:
				close(backend.release)
				<-mutationDone
				t.Fatalf("instance authorization changed during local mutation: %v", err)
			case <-time.After(30 * time.Millisecond):
			}
			close(backend.release)
			if err := <-mutationDone; err != nil {
				t.Fatalf("complete authorized local mutation: %v", err)
			}
			if err := <-changeDone; err != nil {
				t.Fatalf("change authorization after mutation: %v", err)
			}
			deniedBackend := &blockingTargetBackend{entered: make(chan struct{}), release: make(chan struct{})}
			close(deniedBackend.release)
			fresh := &operationCapability{
				client: client, tool: writeTool, args: args, backend: deniedBackend, instanceID: instanceID,
			}
			_, err = fresh.Execute(ctx)
			if !errors.Is(err, ErrDisabled) && !errors.Is(err, ErrToolDenied) {
				t.Fatalf("local mutation after authorization change = %v", err)
			}
			select {
			case <-deniedBackend.entered:
				t.Fatal("local backend ran after authorization was revoked")
			default:
			}
		})
	}
}
