package voice

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/haplydev/hagos/internal/config"
)

const openAIURL = "https://api.openai.com/v1"

// httpClient follows no redirects: a key must not follow a redirect to another server.
var httpClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// openAICall sends a request in the way of OpenAI's API, with key when there
// is one, and reads the answer into into (nil: throw it away).
func openAICall(ctx context.Context, method, addr, key string, body, into any) error {
	var send io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		send = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, addr, send)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	who := req.URL.Host
	resp, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("%s did not answer in time", who)
		}
		return fmt.Errorf("could not reach %s: %w", who, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("%s stopped in the middle of its answer: %w", who, err)
	}

	if resp.StatusCode == http.StatusUnauthorized {
		// Their text has a part of the key in it.
		return fmt.Errorf("%s does not take the key; make a new one and run: hagos phone voice key", who)
	}
	if resp.StatusCode/100 != 2 {
		var fail struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &fail)
		return fmt.Errorf("%s answered %s", who, strings.TrimSuffix(resp.Status+": "+config.Truncate(fail.Error.Message, 300), ": "))
	}
	if into == nil {
		return nil
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("%s sent something that is not the JSON we know: %w", who, err)
	}
	return nil
}
