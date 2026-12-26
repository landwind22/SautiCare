package responder

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"sautihealth.com/sauti/internal/pii"
)

// The move of registered community users into Sauti (Option C; ADR-0063).

// communityColumns are the file's header, in this order. The names and numbers
// in it are personal data: no error names a value, only its line and column.
var communityColumns = []string{"role", "name", "phone", "ward", "stage", "consents_to_transfer", "consent_date"}

// maxCommunityUsers bounds one file.
const maxCommunityUsers = 5000

// CommunityUser is one line of the list.
type CommunityUser struct {
	Line        int
	Role        Role
	Name        pii.PersonName
	Phone       pii.Phone
	Ward, Stage string
}

// ReadCommunityUsers reads the list and names every problem at once. Without
// the person's own yes to the move, and its date, a line is a problem.
// stageWard gives the ward of a stage of the gazetteer in force.
func ReadCommunityUsers(r io.Reader, stageWard map[string]string, now time.Time) ([]CommunityUser, []string, error) {
	in := csv.NewReader(r)
	in.FieldsPerRecord = -1
	header, err := in.Read()
	if err != nil {
		return nil, nil, errors.New("responder: the list has no header line")
	}
	header[0] = strings.TrimPrefix(header[0], "\ufeff") // spreadsheets add it
	if !slices.Equal(header, communityColumns) {
		return nil, nil, fmt.Errorf("responder: the header must be exactly: %s", strings.Join(communityColumns, ","))
	}
	var users []CommunityUser
	var problems []string
	phones := map[string]int{}
	for n := 0; ; n++ {
		row, err := in.Read()
		if errors.Is(err, io.EOF) {
			return users, problems, nil
		}
		line, _ := in.FieldPos(0)
		if err != nil {
			return nil, nil, fmt.Errorf("responder: the list is not valid CSV after %d entries", n) // the csv error may quote a value
		}
		if n >= maxCommunityUsers {
			return nil, nil, fmt.Errorf("responder: more than %d entries", maxCommunityUsers)
		}
		bad := func(what string) { problems = append(problems, fmt.Sprintf("line %d: %s", line, what)) }
		if len(row) != len(communityColumns) {
			bad(fmt.Sprintf("%d columns, want %d", len(row), len(communityColumns)))
			continue
		}
		for i := range row {
			row[i] = strings.TrimSpace(row[i])
		}
		before := len(problems)
		u := CommunityUser{Line: line, Name: pii.NewPersonName(row[1]), Ward: row[3], Stage: row[4]}
		if u.Role, err = ParseRole(row[0]); err != nil {
			bad("role must be vht or transporter")
		}
		if u.Name.Reveal() == "" {
			bad("name is missing")
		}
		if u.Phone, err = pii.ParsePhone(row[2]); err != nil {
			bad("phone is not a telephone number")
		} else if first, dup := phones[u.Phone.E164()]; dup {
			bad(fmt.Sprintf("the same phone as line %d", first))
		} else {
			phones[u.Phone.E164()] = line
		}
		if ward, ok := stageWard[u.Stage]; !ok {
			bad("stage is not in the gazetteer in force")
		} else if ward != u.Ward {
			bad("stage does not belong to this ward")
		}
		if row[5] != "yes" {
			bad("the person has not agreed to the move")
		} else if d, err := time.Parse(time.DateOnly, row[6]); err != nil || d.After(now) {
			bad("consent_date must be a past date such as 2027-01-15")
		}
		if len(problems) == before {
			users = append(users, u)
		}
	}
}

// Cover counts the responders of one role in one ward.
type Cover struct {
	Ward       string
	Role       Role
	Registered int
	// Ready passes the gates now: trained, insured, equipped and active.
	Ready int
}

// Covers says, for each ward and role, whether Sauti could run the community
// layer there. A ward without a ready responder of each role could not.
func Covers(wards []string, rs []Responder, now time.Time) []Cover {
	var out []Cover
	for _, w := range wards {
		for _, role := range Roles() {
			c := Cover{Ward: w, Role: role}
			for _, r := range rs {
				if r.Ward != w || r.Role != role {
					continue
				}
				c.Registered++
				if r.Gates(now) == nil {
					c.Ready++
				}
			}
			out = append(out, c)
		}
	}
	return out
}
