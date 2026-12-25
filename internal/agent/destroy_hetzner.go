package agent

import (
	"net/http"
	"regexp"
)

var digitsRE = regexp.MustCompile(`^[0-9]+$`)

// deleteHetzner deletes this server with the API token that the CLI sent
// with the Arm document. Hetzner has no identity for a server, so the token
// is the only way. Hetzner detaches the volume as part of the delete; the
// agent has unmounted it before.
func (e *Env) deleteHetzner(d selfDelete) error {
	token := d.Secrets["token"]
	if token == "" {
		return fatalf("this server has no Hetzner API token, so it cannot delete itself")
	}
	id, err := e.metadataText(metadataIP+"/hetzner/v1/metadata/instance-id", [2]string{})
	if err != nil || !digitsRE.MatchString(id) {
		// The CLI sent the ID too.
		id = d.Arm.ServerID
	}
	if !digitsRE.MatchString(id) {
		return fatalf("the agent could not find the ID of this server")
	}
	status, body, err := e.apiCall(http.MethodDelete, "https://api.hetzner.cloud/v1/servers/"+id,
		map[string]string{"Authorization": "Bearer " + token})
	if err != nil {
		return err
	}
	return deleteAnswer("Hetzner", status, body)
}
