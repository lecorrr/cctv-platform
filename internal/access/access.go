// Package access says what each role may do.
package access

import "slices"

type Permission string

const (
	ReadCameras   Permission = "cameras.read"
	ReadAlerts    Permission = "alerts.read"
	HandleAlerts  Permission = "alerts.handle"
	ReadWatchlist Permission = "watchlist.read"
	EditWatchlist Permission = "watchlist.edit"
	RunSearches   Permission = "searches.run"
	// PlayRecordings is for any moment. The video of an alert comes with the alert.
	PlayRecordings Permission = "recordings.play"
	ReadAudit      Permission = "audit.read"
)

type Role string

const (
	Operator   Role = "operator"
	Analyst    Role = "analyst"
	Supervisor Role = "supervisor"
	Auditor    Role = "auditor"
)

// The auditor checks the others, so no other role reads the audit log and the auditor sees no events.
var permissions = map[Role][]Permission{
	Operator:   {ReadCameras, ReadAlerts, HandleAlerts},
	Analyst:    {ReadCameras, ReadAlerts, HandleAlerts, ReadWatchlist, RunSearches, PlayRecordings},
	Supervisor: {ReadCameras, ReadAlerts, HandleAlerts, ReadWatchlist, EditWatchlist, RunSearches, PlayRecordings},
	Auditor:    {ReadAudit},
}

func Roles() []Role { return []Role{Operator, Analyst, Supervisor, Auditor} }

func (r Role) Permissions() []Permission { return slices.Clone(permissions[r]) }

func (r Role) Can(p Permission) bool { return slices.Contains(permissions[r], p) }

func (r Role) Valid() bool { return slices.Contains(Roles(), r) }
