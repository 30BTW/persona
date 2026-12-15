package program

import "context"

func (s *Service) IntakeMailboxes(ctx context.Context, accountID string) ([]string, error) {
	boxes, err := s.imap().IntakeMailboxes(ctx, accountID)
	return boxes, hostError(err)
}
