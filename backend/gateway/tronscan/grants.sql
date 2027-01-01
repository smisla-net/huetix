GRANT SELECT, INSERT ON huetix_m0.tron_scan_watch, huetix_m0.tron_scan_tracks, huetix_m0.tron_receipt_jobs, huetix_m0.tron_inbox, huetix_m0.tron_scan_incidents TO {{runtime}};
GRANT UPDATE(page_served,receipt_served,last_lane,generation,lease_until,frontier_ms,head_height,head_ms,head_id,checked_at,held,last_error) ON huetix_m0.tron_scan_watch TO {{runtime}};
GRANT UPDATE(cursor_ms,cycle_hi,page_lo,page_hi,fingerprint,page_no,next_due,last_served,last_completed,attempts,last_error) ON huetix_m0.tron_scan_tracks TO {{runtime}};
GRANT UPDATE(windows,state,checked_at,check_time_ms,result_hash,reason,next_due,last_served,attempts,last_error) ON huetix_m0.tron_receipt_jobs TO {{runtime}};
GRANT SELECT,INSERT,DELETE ON huetix_m0.tron_scan_tokens TO {{runtime}};
GRANT SELECT, UPDATE(head_height,head_id,head_ms,checked_at,last_error,retry_at,held) ON huetix_m0.tron_scan_health TO {{runtime}};
