UPDATE alert_webhook_outbox awo
SET alert_history_id = ah.id
FROM alert_history ah
WHERE awo.alert_history_id IS NULL
  AND awo.event_type = 'raised'
  AND ah.kind = awo.payload->>'kind'
  AND ah.trip_id = (awo.payload->>'trip_id')::bigint
  AND ah.gtfs_trip_id = awo.payload->>'gtfs_trip_id'
  AND date_trunc('microsecond', ah.raised_at) = date_trunc('microsecond', (awo.payload->>'since')::timestamptz);
