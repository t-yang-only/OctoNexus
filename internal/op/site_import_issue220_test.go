package op

import "testing"

func TestSiteImportAllAPIHubAccountsAndProfiles(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	payload := []byte(`{
		"accounts": {
			"accounts": [{
				"id": "acc-1",
				"site_name": "Demo New API",
				"site_url": "https://demo-newapi.example.invalid",
				"site_type": "new-api",
				"authType": "access_token",
				"username": "alice",
				"account_info": {"id": 123, "username": "alice", "access_token": "access-token-demo", "refresh_token": "refresh-token-demo", "token_expires_at": 1893456000},
				"checkIn": {"autoCheckInEnabled": true}
			}]
		},
		"apiCredentialProfiles": {
			"profiles": [{
				"id": "profile-1",
				"name": "OpenAI Profile",
				"baseUrl": "https://api.openai.com",
				"apiKey": "sk-profile-demo",
				"apiType": "openai"
			}]
		}
	}`)
	result, syncIDs, err := SiteImportAllAPIHub(ctx, payload)
	if err != nil {
		t.Fatalf("SiteImportAllAPIHub failed: %v", err)
	}
	if result.CreatedSites != 2 || result.CreatedAccounts != 2 || result.SkippedAccounts != 0 {
		t.Fatalf("unexpected import result: %+v", result)
	}
	if len(syncIDs) != 2 {
		t.Fatalf("scheduled sync accounts=%d want 2", len(syncIDs))
	}
	sites, err := SiteList(ctx)
	if err != nil {
		t.Fatalf("SiteList failed: %v", err)
	}
	if len(sites) != 2 {
		t.Fatalf("sites=%d want 2", len(sites))
	}
	byName := make(map[string]int)
	for _, site := range sites {
		byName[site.Name] = len(site.Accounts)
	}
	if byName["Demo New API"] != 1 {
		t.Fatalf("imported site accounts mismatch: %+v", byName)
	}
}
