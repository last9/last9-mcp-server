Fetch chronological context around a log. Choose one anchor, preferably `timestamp_ns` copied exactly, or timestamp_iso. Use trace_id or scope by service, resource_filters or attribute_filters (exact matches). Only allow service fallback explicitly and report fell_back_to_service.

before and after cannot both be zero. after includes the anchor if present. Report partial results and failed chunks. Window exhaustion only means the search limit was reached. Over 32000 bytes, l9_raw_limit and hint flag retention of the closest entries.
