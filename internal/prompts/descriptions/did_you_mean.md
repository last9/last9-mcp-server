Check uncertain spellings, abbreviations and empty lookups before querying — never call `did_you_mean` to list which log fields a service emitted in a time window (call `get_log_attributes_for_pipeline` with `ServiceName` instead). Pass `query` and optionally type. Returns up to three catalog matches scored 0–100%. Reordered exact words rank first.

For type=log_attribute, specify service to include body fields alongside indexed fields (default 15 minutes). Use filter_field. Body fields need the parse stage from get_log_attributes_for_pipeline.
