// This file exposes current file-account tools and non-mutating checks to the owner settings API.
package app

import (
	"context"

	"falco/internal/files"
	"falco/internal/web"
)

// fileAccountStatus connects the owner account status callbacks to the authorized files adapter.
type fileAccountStatus struct {
	client *files.Client
}

var _ web.FileAccountStatus = (*fileAccountStatus)(nil)

// Check runs one bounded, authorized backend check without invoking plugin code or mutating files.
func (s *fileAccountStatus) Check(ctx context.Context, instanceID string) error {
	if s == nil || s.client == nil {
		return files.ErrUnsupported
	}
	return s.client.Check(ctx, instanceID)
}

// Tools reports only the account's exact currently callable worker tool names.
func (s *fileAccountStatus) Tools(ctx context.Context, instanceID string) ([]string, error) {
	if s == nil || s.client == nil {
		return nil, files.ErrUnsupported
	}
	tools, err := s.client.AuthorizedTools(ctx, instanceID)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
	}
	return names, nil
}
