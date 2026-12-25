package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const (
	azureIMDS       = metadataIP + "/metadata"
	azureManagement = "https://management.azure.com"
	// azureComputeAPI is the version of the virtual machine API.
	azureComputeAPI = "2024-07-01"
)

// deleteAzure deletes this server with the managed identity that the
// provider gave it. No secret is stored: the metadata service hands out a
// token for the identity.
//
// The provider creates the system disk, the network interface and the
// address with the delete option "Delete", so they go with the server. The
// volume has the option "Detach" and stays.
func (e *Env) deleteAzure(d selfDelete) error {
	meta := [2]string{"Metadata", "true"}

	q := url.Values{"api-version": {"2018-02-01"}, "resource": {azureManagement + "/"}}
	// With one user-assigned identity on the server, the service picks it
	// on its own. The CLI can name it when a server has more than one.
	if id := d.Secrets["client_id"]; id != "" {
		q.Set("client_id", id)
	} else if id := d.Secrets["identity_resource_id"]; id != "" {
		q.Set("msi_res_id", id)
	}
	body, status, err := e.httpGet(azureIMDS+"/identity/oauth2/token?"+q.Encode(), meta)
	if err != nil {
		return fmt.Errorf("the metadata service of Azure did not answer: %v", err)
	}
	if status != http.StatusOK {
		msg := fmt.Sprintf("Azure gave this server no token for its managed identity (status %d): %s", status, apiMessage(body))
		if status == http.StatusBadRequest {
			// "Identity not found": the server has no identity.
			return fatalf("%s", msg)
		}
		return fmt.Errorf("%s", msg)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if json.Unmarshal(body, &tok) != nil || tok.AccessToken == "" {
		return fmt.Errorf("Azure gave an answer without a token")
	}

	resourceID, err := e.metadataText(azureIMDS+"/instance/compute/resourceId?api-version=2021-02-01&format=text", meta)
	if err != nil || !strings.HasPrefix(resourceID, "/subscriptions/") {
		if strings.HasPrefix(d.Arm.ServerID, "/subscriptions/") {
			resourceID = d.Arm.ServerID
		} else {
			return fmt.Errorf("the agent could not read the resource ID of this server from Azure")
		}
	}

	// forceDeletion skips the graceful shutdown. Everything that writes to
	// the volume is stopped already.
	target := azureManagement + resourceID + "?api-version=" + azureComputeAPI + "&forceDeletion=true"
	st, answer, err := e.apiCall(http.MethodDelete, target, map[string]string{"Authorization": "Bearer " + tok.AccessToken})
	if err != nil {
		return err
	}
	switch st {
	case http.StatusUnauthorized:
		// The token was refused. The next try gets a new one.
		return fmt.Errorf("Azure did not take the token of this server (status 401): %s", apiMessage(answer))
	case http.StatusForbidden:
		// The identity has no role that allows the delete. Only the user
		// can repair that. A role that was given a moment ago can also
		// need some minutes; the watch loop tries again every 5 minutes.
		return fatalf("Azure refused the delete (status 403): %s. The managed identity of this server needs the role Virtual Machine Contributor on the resource group of Salvo", apiMessage(answer))
	}
	return deleteAnswer("Azure", st, answer)
}
