package responder

import (
	"strings"
	"testing"
	"time"
)

var (
	listDay    = time.Date(2027, 1, 20, 9, 0, 0, 0, time.UTC)
	listStages = map[string]string{"s1": "w1", "s2": "w2"}
)

const listHeader = "role,name,phone,ward,stage,consents_to_transfer,consent_date\n"

func TestEveryProblemOfTheListIsNamedWithoutAValue(t *testing.T) {
	list := "\ufeff" + listHeader +
		"vht,Test Person One,0772000301,w1,s1,yes,2027-01-15\n" +
		"transporter, Test Person Two ,+256772000302,w2,s2,yes,2027-01-15\n" +
		"nurse,Secret Name,0772000303,w1,s1,yes,2027-01-15\n" +
		"vht,,0772000304,w1,s1,yes,2027-01-15\n" +
		"vht,Secret Name,12,w1,s1,yes,2027-01-15\n" +
		"vht,Secret Name,256772000301,w1,s1,yes,2027-01-15\n" +
		"vht,Secret Name,0772000305,w1,s9,yes,2027-01-15\n" +
		"vht,Secret Name,0772000306,w2,s1,yes,2027-01-15\n" +
		"vht,Secret Name,0772000307,w1,s1,no,2027-01-15\n" +
		"vht,Secret Name,0772000308,w1,s1,,\n" +
		"vht,Secret Name,0772000309,w1,s1,yes,2027-02-15\n" +
		"vht,Secret Name\n"
	users, problems, err := ReadCommunityUsers(strings.NewReader(list), listStages, listDay)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || users[0].Line != 2 || users[1].Name.Reveal() != "Test Person Two" || users[1].Phone.E164() != "+256772000302" {
		t.Errorf("users = %+v", users)
	}
	want := []string{"line 4: role", "line 5: name", "line 6: phone", "line 7: the same phone as line 2", "line 8: stage is not", "line 9: stage does not belong",
		"line 10: the person has not agreed", "line 11: the person has not agreed", "line 12: consent_date", "line 13: 2 columns"}
	if len(problems) != len(want) {
		t.Fatalf("%d problems, want %d: %v", len(problems), len(want), problems)
	}
	for i, w := range want {
		if !strings.HasPrefix(problems[i], w) {
			t.Errorf("problem %d: %q, want %q", i, problems[i], w)
		}
		if strings.Contains(problems[i], "Secret") || strings.Contains(problems[i], "77200") {
			t.Errorf("a problem shows personal data: %q", problems[i])
		}
	}
}

func TestAListWithAnotherFormIsRefusedWithoutAValue(t *testing.T) {
	for _, list := range []string{"", "name,phone\nSecret Name,0772000301\n", listHeader + "vht,\"Secret Name,0772000301\n", listHeader + "\"Secret Name"} {
		_, _, err := ReadCommunityUsers(strings.NewReader(list), listStages, listDay)
		if err == nil || strings.Contains(err.Error(), "Secret") || strings.Contains(err.Error(), "77200") {
			t.Errorf("%q: err = %v", list, err)
		}
	}
}

func TestAWardIsReadyOnlyWithSomebodyWhoPassesTheGates(t *testing.T) {
	past, future := listDay.AddDate(-1, 0, 0), listDay.AddDate(1, 0, 0)
	ready := Responder{Role: RoleVHT, Ward: "w1", Status: StatusActive, CertifiedAt: &past, InsuredUntil: &future, KitOK: true}
	moved := Responder{Role: RoleVHT, Ward: "w1", Status: StatusActive} // moved from the old list: no gate is open yet
	got := Covers([]string{"w1", "w2"}, []Responder{ready, moved}, listDay)
	if len(got) != 4 || got[0] != (Cover{"w1", RoleVHT, 2, 1}) || got[1] != (Cover{"w1", RoleTransporter, 0, 0}) || got[2].Ready != 0 {
		t.Errorf("covers = %+v", got)
	}
}
