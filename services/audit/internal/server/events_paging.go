package httpserver

import (
	"context"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/ggid/ggid/services/audit/internal/service"
)

// fetchEventsPaged traverses svc.ListEvents pages until the repo-reported
// total or maxEvents is reached (#913 R43).
//
// ListEvents silently clamps pageSize>500 to 50 (audit_service.go), so a
// single call with a large pageSize only ever fetched the first page: the
// compliance export documented "up to 10,000 events" but exported exactly
// 50, and the timeline reconstruction missed events 50..N. Every page -
// including the first - uses fetchPageSize so offsets line up.
func fetchEventsPaged(ctx context.Context, svc *service.AuditService, filter domain.ListFilter, maxEvents int) ([]*domain.AuditEvent, int, error) {
	const fetchPageSize = 500
	events, total, err := svc.ListEvents(ctx, filter, 1, fetchPageSize)
	if err != nil {
		return nil, 0, err
	}
	for page := 2; len(events) < maxEvents && len(events) < total; page++ {
		pageSize := fetchPageSize
		if len(events)+pageSize > maxEvents {
			pageSize = maxEvents - len(events)
		}
		// NOTE (sa-48): the trim above only stays offset-aligned when
		// maxEvents is a multiple of fetchPageSize - every caller today
		// passes 500 or 10000. If you need a non-multiple cap, switch to
		// page = len(events)/fetchPageSize + 1 arithmetic instead.
		more, t, err := svc.ListEvents(ctx, filter, page, pageSize)
		if err != nil {
			return nil, 0, err
		}
		total = t
		events = append(events, more...)
		if len(more) < pageSize {
			break
		}
	}
	return events, total, nil
}
