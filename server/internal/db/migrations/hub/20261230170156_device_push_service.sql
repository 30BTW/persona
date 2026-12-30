-- Android push transport support (#4042): push_service ("", "apns", "fcm", "unifiedpush"),
-- provider token (FCM registration token), and direct distributor endpoint (UnifiedPush).
-- Expand-only defaults preserve N-1 compatibility for existing APNs-only hub slots.
ALTER TABLE devices ADD COLUMN push_service text NOT NULL DEFAULT '';
ALTER TABLE devices ADD COLUMN push_token text NOT NULL DEFAULT '';
ALTER TABLE devices ADD COLUMN push_endpoint text NOT NULL DEFAULT '';
