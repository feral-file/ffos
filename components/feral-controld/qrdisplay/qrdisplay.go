package qrdisplay

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/playercontrol"
)

const mintPairingDisplayCommand = "mintPairingDisplay"

const (
	mintPairingDisplayPairingCode     = "pairing_code"
	mintPairingDisplayRequestReceived = "request_received"
	mintPairingDisplayCreatingToken   = "creating_token"
	mintPairingDisplayHidden          = "hidden"
)

func ShowPairingCode(ctx context.Context, player playercontrol.Sender, pairingCode string) error {
	pairingCode = strings.TrimSpace(pairingCode)
	if pairingCode == "" {
		return errors.New("pairing code is required")
	}
	return sendMintPairingDisplay(ctx, player, map[string]any{
		"state":       mintPairingDisplayPairingCode,
		"pairingCode": pairingCode,
	})
}

func ShowRequestReceived(ctx context.Context, player playercontrol.Sender, browserName string) error {
	return sendMintPairingDisplay(ctx, player, map[string]any{
		"state":       mintPairingDisplayRequestReceived,
		"browserName": strings.TrimSpace(browserName),
	})
}

func ShowCreatingToken(ctx context.Context, player playercontrol.Sender, browserName string) error {
	return sendMintPairingDisplay(ctx, player, map[string]any{
		"state":       mintPairingDisplayCreatingToken,
		"browserName": strings.TrimSpace(browserName),
	})
}

func ShowDefaultDisplay(ctx context.Context, player playercontrol.Sender) error {
	return sendMintPairingDisplay(ctx, player, map[string]any{
		"state": mintPairingDisplayHidden,
	})
}

func sendMintPairingDisplay(ctx context.Context, player playercontrol.Sender, request map[string]any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if player == nil {
		return errors.New("player is required")
	}

	result, err := player.Send(ctx, commands.Command{Type: mintPairingDisplayCommand, Arguments: request})
	if err != nil {
		return err
	}
	return validateMintPairingDisplayResult(result)
}

func validateMintPairingDisplayResult(result any) error {
	response, err := playerReply(result)
	if err != nil {
		return err
	}
	ok, okType := response["ok"].(bool)
	if !okType {
		return fmt.Errorf("mint pairing display response missing ok: %v", response)
	}
	if !ok {
		return fmt.Errorf("mint pairing display rejected request: %v", response)
	}
	return nil
}

// playerReply unwraps the player's answer: playercontrol.Native replies
// {"message": {"ok": ...}}; a bare {"ok": ...} is accepted as well.
func playerReply(result any) (map[string]any, error) {
	resultMap, ok := result.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("mint pairing display returned unsupported result type %T", result)
	}
	if message, ok := resultMap["message"].(map[string]any); ok {
		return message, nil
	}
	return resultMap, nil
}
