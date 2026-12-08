package provider

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/mtn/terraform-provider-mtncloud/internal/client"
)

// accClient is a client for the acceptance tenant, from the same MTNCLOUD_API_* variables as the provider.
func accClient(t *testing.T) *client.Client {
	t.Helper()
	token := os.Getenv("MTNCLOUD_API_TOKEN")
	if f := os.Getenv("MTNCLOUD_API_TOKEN_FILE"); token == "" && f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		token = strings.TrimSpace(string(b))
	}
	c, err := client.New(client.Config{URL: os.Getenv("MTNCLOUD_API_URL"), Token: token,
		Username: os.Getenv("MTNCLOUD_API_USERNAME"), Password: os.Getenv("MTNCLOUD_API_PASSWORD"), Tenant: os.Getenv("MTNCLOUD_API_TENANT")})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestAccSecurityGroup_Active creates a group on MTN Cloud and checks MTN Cloud itself reports it
// active (9.0.1 recorded groups created without "active" as inactive, 2026-12-03), that the next plan
// is empty, and that destroy removes it. Test tenant only: TF_ACC=1, MTNCLOUD_API_*, and
// MTNCLOUD_ACC_PROJECT (default "admin").
func TestAccSecurityGroup_Active(t *testing.T) {
	if os.Getenv("TF_ACC") == "" || os.Getenv("MTNCLOUD_API_URL") == "" {
		t.Skip("acceptance test: set TF_ACC=1 and MTNCLOUD_API_*")
	}
	project := os.Getenv("MTNCLOUD_ACC_PROJECT")
	if project == "" {
		project = "admin"
	}
	c := accClient(t)
	name := "tf-acc-sg-" + acctest.RandString(8)
	res := "mtncloud_security_group.acc"
	cfg := fmt.Sprintf(`
resource "mtncloud_security_group" "acc" {
  name        = %q
  project     = %q
  description = "acceptance test: active flag"
}
`, name, project)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(),
		Steps: []resource.TestStep{
			{Config: cfg, Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(res, "active", "true"),
				func(s *terraform.State) error {
					id, _ := strconv.ParseInt(s.RootModule().Resources[res].Primary.ID, 10, 64)
					g, err := c.GetSecurityGroup(t.Context(), id)
					if err != nil {
						return err
					}
					if !g.Active {
						return fmt.Errorf("MTN Cloud reports security group %d as inactive", id)
					}
					return nil
				})},
			{Config: cfg, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
		},
		CheckDestroy: func(s *terraform.State) error {
			for _, r := range s.RootModule().Resources {
				if r.Type != "mtncloud_security_group" {
					continue
				}
				id, _ := strconv.ParseInt(r.Primary.ID, 10, 64)
				_, err := c.GetSecurityGroup(t.Context(), id)
				if err == nil {
					return fmt.Errorf("security group %d still exists after destroy", id)
				}
				if !client.IsNotFound(err) {
					return fmt.Errorf("checking security group %d after destroy: %w", id, err)
				}
			}
			return nil
		},
	})
}
