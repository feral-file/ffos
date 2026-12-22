package qrdisplay

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/feral-file/ffos-user/components/feral-controld/mocks"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShowPairingCode_RejectsMalformedReplies(t *testing.T) {
	tests := []struct {
		name    string
		result  any
		wantErr string
	}{
		{
			name:    "missing ok",
			result:  map[string]any{"error": "missing handler status"},
			wantErr: "missing ok",
		},
		{
			name:    "nil result",
			result:  nil,
			wantErr: "unsupported result type <nil>",
		},
		{
			name:    "non map result",
			result:  "ok",
			wantErr: "unsupported result type string",
		},
		{
			name:    "message missing ok",
			result:  map[string]any{"message": map[string]any{"error": "missing ok"}},
			wantErr: "missing ok",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ShowPairingCode(context.Background(), mocks.CommandSender{Player: &fakePlayer{result: tt.result}}, "PAIR-123")
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestShowPairingCode_RequiresApplicationOK(t *testing.T) {
	err := ShowPairingCode(context.Background(), mocks.CommandSender{Player: &fakePlayer{result: map[string]any{"ok": false, "error": "overlay unavailable"}}}, "PAIR-123")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rejected request")
}

func TestShowPairingCode_AcceptsMessageWrappedApplicationOK(t *testing.T) {
	result := map[string]any{
		"message": map[string]any{"ok": true},
	}

	err := ShowPairingCode(context.Background(), mocks.CommandSender{Player: &fakePlayer{result: result}}, "PAIR-123")

	require.NoError(t, err)
}

func TestMintPairingDisplayCommands_EmitPlayerContractStates(t *testing.T) {
	tests := []struct {
		name      string
		send      func(*fakePlayer) error
		wantState string
	}{
		{
			name: "pairing code",
			send: func(c *fakePlayer) error {
				return ShowPairingCode(context.Background(), mocks.CommandSender{Player: c}, "PAIR-123")
			},
			wantState: "pairing_code",
		},
		{
			name: "request received",
			send: func(c *fakePlayer) error {
				return ShowRequestReceived(context.Background(), mocks.CommandSender{Player: c}, "Chrome")
			},
			wantState: "request_received",
		},
		{
			name: "creating token",
			send: func(c *fakePlayer) error {
				return ShowCreatingToken(context.Background(), mocks.CommandSender{Player: c}, "Chrome")
			},
			wantState: "creating_token",
		},
		{
			name: "hidden",
			send: func(c *fakePlayer) error {
				return ShowDefaultDisplay(context.Background(), mocks.CommandSender{Player: c})
			},
			wantState: "hidden",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			playerFake := &fakePlayer{result: map[string]any{"message": map[string]any{"ok": true}}}

			require.NoError(t, tt.send(playerFake))

			request := requireMintPairingDisplayRequest(t, playerFake.payload)
			assert.Equal(t, tt.wantState, request["state"])
		})
	}
}

type fakePlayer struct {
	result  any
	err     error
	payload string
}

func (f *fakePlayer) Ready() bool { return true }

func (f *fakePlayer) Send(payload string) (interface{}, error) {
	if !strings.Contains(payload, `"command":"mintPairingDisplay"`) {
		return nil, errors.New("unexpected command")
	}
	f.payload = payload
	if f.err != nil {
		return nil, f.err
	}
	return f.result, nil
}

var _ mocks.Player = (*fakePlayer)(nil)

func requireMintPairingDisplayRequest(t *testing.T, payload string) map[string]any {
	t.Helper()

	var command struct {
		Command string         `json:"command"`
		Request map[string]any `json:"request"`
	}
	require.NoError(t, json.Unmarshal([]byte(payload), &command))
	require.Equal(t, "mintPairingDisplay", command.Command)
	require.NotNil(t, command.Request)
	return command.Request
}
