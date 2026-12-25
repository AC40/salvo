package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const (
	gcpMetadata = "http://metadata.google.internal/computeMetadata/v1"
	gcpCompute  = "https://compute.googleapis.com/compute/v1"
)

// deleteGCP deletes this server with the service account that the provider
// gave it. No secret is stored: the metadata server hands out a token.
//
// The boot disk is created with auto-delete and goes with the server. The
// volume is attached without auto-delete and stays.
func (e *Env) deleteGCP(d selfDelete) error {
	flavor := [2]string{"Metadata-Flavor", "Google"}
	get := func(path string) (string, error) {
		v, err := e.metadataText(gcpMetadata+path, flavor)
		if err != nil {
			// The address works when the name does not resolve.
			v, err = e.metadataText(metadataIP+"/computeMetadata/v1"+path, flavor)
		}
		return v, err
	}

	raw, err := get("/instance/service-accounts/default/token")
	if err != nil {
		if strings.Contains(err.Error(), "status 404") {
			return fatalf("this server has no service account, so it cannot delete itself")
		}
		return fmt.Errorf("Google Cloud gave this server no token: %v", err)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if json.Unmarshal([]byte(raw), &tok) != nil || tok.AccessToken == "" {
		return fmt.Errorf("Google Cloud gave an answer without a token")
	}
	project, err1 := get("/project/project-id")
	zone, err2 := get("/instance/zone") // projects/<number>/zones/<zone>
	name, err3 := get("/instance/name")
	if err1 != nil || err2 != nil || err3 != nil || project == "" || zone == "" || name == "" {
		return fmt.Errorf("the agent could not read the project, zone and name of this server from Google Cloud")
	}
	zone = zone[strings.LastIndex(zone, "/")+1:]

	target := fmt.Sprintf("%s/projects/%s/zones/%s/instances/%s", gcpCompute,
		url.PathEscape(project), url.PathEscape(zone), url.PathEscape(name))
	st, answer, err := e.apiCall(http.MethodDelete, target, map[string]string{"Authorization": "Bearer " + tok.AccessToken})
	if err != nil {
		return err
	}
	if st == http.StatusForbidden {
		// The scope of the server allows the call, but the service account
		// has no role with the permission. Only the user can repair that.
		return fatalf("Google Cloud refused the delete (status 403): %s. Give the default compute service account of the project %s the role Compute Instance Admin (roles/compute.instanceAdmin.v1)", apiMessage(answer), project)
	}
	return deleteAnswer("Google Cloud", st, answer)
}
