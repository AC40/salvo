package azure

import (
	"os"
	"path/filepath"
	"testing"
)

func TestActiveSubscriptionFromTheProfile(t *testing.T) {
	dir := t.TempDir()
	env := func(k string) string { return map[string]string{"AZURE_CONFIG_DIR": dir}[k] }
	const one, two = "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222"
	sub := func(id, def, cloud string) string {
		return `{"id":"` + id + `","name":"Example","state":"Enabled","isDefault":` + def + `,"environmentName":"` + cloud + `"}`
	}
	const unclear = "ask az"
	cases := map[string]string{
		"\xef\xbb\xbf" + `{"subscriptions":[` + sub(one, "false", "AzureCloud") + "," + sub(two, "true", "AzureCloud") + `]}`: two,
		// Not clear, or another cloud: ask the program.
		`{"subscriptions":[` + sub(one, "true", "AzureCloud") + "," + sub(two, "true", "AzureCloud") + `]}`: unclear,
		`{"subscriptions":[` + sub(one, "true", "AzureChinaCloud") + `]}`:                                   unclear,
		`{"subscriptions":[]}`: "",
		`broken`:               unclear,
	}
	for text, want := range cases {
		if err := os.WriteFile(filepath.Join(dir, "azureProfile.json"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		creds, source, ok, sure := activeSubscription(env, os.UserHomeDir)
		if sure != (want != unclear) {
			t.Errorf("%s: sure %v", text, sure)
		}
		if want == unclear {
			want = ""
		}
		if ok != (want != "") || creds[keySubscription] != want || (ok && source != "the Azure CLI login (Example)") {
			t.Errorf("%s: %v %q %v", text, creds, source, ok)
		}
	}
	home := func() (string, error) { return filepath.Join(dir, "nobody"), nil }
	if _, _, ok, sure := activeSubscription(func(string) string { return "" }, home); ok || !sure {
		t.Error("no file means no login")
	}
}
