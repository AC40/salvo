package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

// selfDelete asks the cloud to delete this server. Each cloud has its own
// small file. The agent uses plain HTTP and no cloud SDK, so that it stays
// one small program.
type selfDelete struct {
	Machine *agentapi.Machine
	Arm     agentapi.Arm
	Secrets map[string]string
}

// deleteSelf makes one delete call. It returns nil when the cloud accepted
// the call, or when the server is gone already.
func (e *Env) deleteSelf(d selfDelete) error {
	cloud := ""
	if d.Machine != nil {
		cloud = d.Machine.Provider
	}
	if cloud == "" {
		cloud = e.detectCloud()
	}
	switch cloud {
	case cloudHetzner:
		return e.deleteHetzner(d)
	case cloudAzure:
		return e.deleteAzure(d)
	case cloudGCP:
		return e.deleteGCP(d)
	case "":
		return errors.New("the agent cannot tell which cloud this server is in")
	}
	return fmt.Errorf("the agent does not know how to delete a server of the provider %q", cloud)
}

// deleteWithRetry tries the delete a few times. A cloud API can fail for a
// moment, and a server that stays costs money.
func (e *Env) deleteWithRetry(d selfDelete) error {
	waits := []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second}
	var err error
	for attempt := 0; ; attempt++ {
		if err = e.deleteSelf(d); err == nil {
			return nil
		}
		var fatal *fatalError
		if errors.As(err, &fatal) || attempt >= len(waits) {
			return err
		}
		e.logf("the delete failed (%v). Trying again in %d seconds", err, int(waits[attempt].Seconds()))
		e.Sleep(waits[attempt])
	}
}

// fatalError is a failure that a retry cannot repair, such as a missing or
// refused token.
type fatalError struct{ msg string }

func (f *fatalError) Error() string { return f.msg }

func fatalf(format string, args ...any) error { return &fatalError{msg: fmt.Sprintf(format, args...)} }

// apiCall sends one request and returns the status and the body.
func (e *Env) apiCall(method, url string, header map[string]string) (int, []byte, error) {
	req, err := http.NewRequest(method, url, bytes.NewReader(nil))
	if err != nil {
		return 0, nil, err
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := e.HTTP.Do(req)
	if err != nil {
		// The error of the HTTP client names the URL and never a header,
		// so no secret can be in it.
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, body, nil
}

// metadataText reads one value from the metadata service.
func (e *Env) metadataText(url string, header [2]string) (string, error) {
	body, status, err := e.httpGet(url, header)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("status %d", status)
	}
	return strings.TrimSpace(string(body)), nil
}

// apiMessage pulls the message for people out of an error answer. Every one
// of the three clouds answers with {"error": {"message": ...}}.
func apiMessage(body []byte) string {
	var doc struct {
		Error struct {
			Message string `json:"message"`
			Code    any    `json:"code"`
		} `json:"error"`
		// The token service of Azure answers in another shape.
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &doc)
	msg := doc.Error.Message
	if msg == "" {
		msg = doc.Description
	}
	if msg == "" {
		msg = strings.TrimSpace(string(body))
	}
	msg = strings.Join(strings.Fields(msg), " ")
	if len(msg) > 240 {
		msg = msg[:240] + "..."
	}
	return msg
}

// deleteAnswer turns the answer of a DELETE call into nil or an error.
func deleteAnswer(cloud string, status int, body []byte) error {
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusNotFound:
		// The server is gone, or is going. That is what we asked for.
		return nil
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return fatalf("%s refused the delete (status %d): %s", cloud, status, apiMessage(body))
	}
	return fmt.Errorf("%s answered the delete with status %d: %s", cloud, status, apiMessage(body))
}
