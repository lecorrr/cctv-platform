package alert

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/lecorrr/cctv-platform/internal/gen/eventsv1"
)

const siteSuffix = ".site"

// SiteSubject is where a centre announces the alerts of one of its sites.
func SiteSubject(site uuid.UUID) string { return "alerts.v1." + site.String() + siteSuffix }

func SiteMessageID(site, id uuid.UUID, version int) string {
	return site.String() + ":" + id.String() + ":" + strconv.Itoa(version)
}

func IsFromSite(subject string) bool { return strings.HasSuffix(subject, siteSuffix) }

// DecodeSiteAlert returns the site and the alert that a message on SiteSubject is about.
func DecodeSiteAlert(data []byte) (site, id uuid.UUID, err error) {
	var msg eventsv1.SiteAlertChanged
	if err := proto.Unmarshal(data, &msg); err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("decode the alert of a site: %w", err)
	}
	if site, err = uuid.Parse(msg.GetSiteId()); err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("decode the alert of a site: %w", err)
	}
	if id, err = uuid.Parse(msg.GetAlertId()); err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("decode the alert of a site: %w", err)
	}
	return site, id, nil
}
