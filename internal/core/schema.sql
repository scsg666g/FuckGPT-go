CREATE TABLE account_auth_credentials (
	id INTEGER NOT NULL, 
	account_id INTEGER NOT NULL, 
	scope VARCHAR NOT NULL, 
	provider_name VARCHAR NOT NULL, 
	credential_type VARCHAR NOT NULL, 
	"key" VARCHAR NOT NULL, 
	value VARCHAR NOT NULL, 
	is_primary BOOLEAN NOT NULL, 
	source VARCHAR NOT NULL, 
	metadata_json VARCHAR NOT NULL, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (id), 
	CONSTRAINT uq_account_auth_credentials_key UNIQUE (account_id, scope, provider_name, "key"), 
	FOREIGN KEY(account_id) REFERENCES accounts (id) ON DELETE CASCADE
);

CREATE TABLE account_codex_auth (
	account_id INTEGER NOT NULL, 
	codex_email VARCHAR NOT NULL, 
	codex_account_id VARCHAR NOT NULL, 
	codex_plan_type VARCHAR NOT NULL, 
	auth_path VARCHAR NOT NULL, 
	expires_at DATETIME, 
	last_refresh DATETIME, 
	has_access_token BOOLEAN NOT NULL, 
	has_refresh_token BOOLEAN NOT NULL, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (account_id), 
	FOREIGN KEY(account_id) REFERENCES accounts (id) ON DELETE CASCADE
);

CREATE TABLE account_push_deliveries (
	id INTEGER NOT NULL, 
	account_id INTEGER NOT NULL, 
	target_key VARCHAR NOT NULL, 
	target_label VARCHAR NOT NULL, 
	payload_format VARCHAR NOT NULL, 
	status VARCHAR NOT NULL, 
	attempt_count INTEGER NOT NULL, 
	http_status INTEGER NOT NULL, 
	last_error VARCHAR NOT NULL, 
	last_attempt_at DATETIME, 
	pushed_at DATETIME, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (id), 
	CONSTRAINT uq_account_push_delivery_target UNIQUE (account_id, target_key), 
	FOREIGN KEY(account_id) REFERENCES accounts (id) ON DELETE CASCADE
);

CREATE TABLE account_security_profile (
	account_id INTEGER NOT NULL, 
	phone_bound BOOLEAN NOT NULL, 
	phone_number_masked VARCHAR NOT NULL, 
	mfa_enabled BOOLEAN NOT NULL, 
	amr_json VARCHAR NOT NULL, 
	raw_json VARCHAR NOT NULL, 
	checked_at DATETIME, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (account_id), 
	FOREIGN KEY(account_id) REFERENCES accounts (id) ON DELETE CASCADE
);

CREATE TABLE account_status (
	account_id INTEGER NOT NULL, 
	lifecycle_status VARCHAR NOT NULL, 
	validity_status VARCHAR NOT NULL, 
	display_status VARCHAR NOT NULL, 
	remote_email VARCHAR NOT NULL, 
	region VARCHAR NOT NULL, 
	checked_at DATETIME, 
	last_error VARCHAR NOT NULL, 
	invalid_check_count INTEGER NOT NULL, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (account_id), 
	FOREIGN KEY(account_id) REFERENCES accounts (id) ON DELETE CASCADE
);

CREATE TABLE account_subscription (
	account_id INTEGER NOT NULL, 
	plan_type VARCHAR NOT NULL, 
	plan_state VARCHAR NOT NULL, 
	source VARCHAR NOT NULL, 
	trial_end_time INTEGER NOT NULL, 
	cashier_url VARCHAR NOT NULL, 
	raw_json VARCHAR NOT NULL, 
	checked_at DATETIME, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (account_id), 
	FOREIGN KEY(account_id) REFERENCES accounts (id) ON DELETE CASCADE
);

CREATE TABLE account_traffic_events (
	id INTEGER NOT NULL, 
	account_id INTEGER, 
	task_id VARCHAR NOT NULL, 
	stage VARCHAR NOT NULL, 
	egress_mode VARCHAR NOT NULL, 
	via_front_proxy BOOLEAN NOT NULL, 
	bytes_upload INTEGER NOT NULL, 
	bytes_download INTEGER NOT NULL, 
	connections INTEGER NOT NULL, 
	success BOOLEAN NOT NULL, 
	error VARCHAR NOT NULL, 
	duration_ms INTEGER NOT NULL, 
	detail_json VARCHAR NOT NULL, 
	created_at DATETIME NOT NULL, 
	PRIMARY KEY (id), 
	FOREIGN KEY(account_id) REFERENCES accounts (id) ON DELETE SET NULL
);

CREATE TABLE account_usage_snapshot (
	id INTEGER NOT NULL, 
	account_id INTEGER NOT NULL, 
	provider VARCHAR NOT NULL, 
	plan_type VARCHAR NOT NULL, 
	used_percent FLOAT, 
	limit_reached BOOLEAN NOT NULL, 
	reset_at INTEGER NOT NULL, 
	credits_json VARCHAR NOT NULL, 
	raw_json VARCHAR NOT NULL, 
	checked_at DATETIME NOT NULL, 
	created_at DATETIME NOT NULL, 
	PRIMARY KEY (id), 
	FOREIGN KEY(account_id) REFERENCES accounts (id) ON DELETE CASCADE
);

CREATE TABLE accounts (
	id INTEGER NOT NULL, 
	platform VARCHAR NOT NULL, 
	email VARCHAR NOT NULL, 
	password VARCHAR NOT NULL, 
	user_id VARCHAR NOT NULL, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (id), 
	CONSTRAINT uq_accounts_platform_email UNIQUE (platform, email)
);

CREATE TABLE changpt2api_connection (
	id INTEGER NOT NULL, 
	address VARCHAR NOT NULL, 
	timeout INTEGER NOT NULL, 
	admin_key VARCHAR NOT NULL, 
	enabled BOOLEAN NOT NULL, 
	PRIMARY KEY (id)
);

CREATE TABLE configs (
	"key" VARCHAR NOT NULL, 
	value VARCHAR NOT NULL, 
	PRIMARY KEY ("key")
);

CREATE TABLE data_migrations (
	"key" VARCHAR NOT NULL, 
	completed_at DATETIME NOT NULL, 
	detail_json VARCHAR NOT NULL, 
	PRIMARY KEY ("key")
);

CREATE TABLE kaikaimail_aliases (
	mother_email VARCHAR NOT NULL, 
	alias_email VARCHAR NOT NULL, 
	PRIMARY KEY (mother_email)
);

CREATE TABLE kakao_pipelines (
	id INTEGER NOT NULL, 
	account_id INTEGER NOT NULL, 
	state VARCHAR NOT NULL, 
	payment_method VARCHAR NOT NULL, 
	supplier_setting_id INTEGER, 
	supplier_name VARCHAR NOT NULL, 
	supplier_base_url VARCHAR NOT NULL, 
	supplier_cdk_key VARCHAR NOT NULL, 
	supplier_order_id VARCHAR NOT NULL, 
	supplier_customer_token VARCHAR NOT NULL, 
	supplier_poll_url VARCHAR NOT NULL, 
	supplier_status VARCHAR NOT NULL, 
	supplier_response_json VARCHAR NOT NULL, 
	supplier_processing_started_at DATETIME, 
	supplier_deadline_at DATETIME, 
	payment_url VARCHAR NOT NULL, 
	scanner_setting_id INTEGER, 
	scanner_driver VARCHAR NOT NULL, 
	scanner_name VARCHAR NOT NULL, 
	scanner_base_url VARCHAR NOT NULL, 
	scanner_cdk_key VARCHAR NOT NULL, 
	scanner_order_id VARCHAR NOT NULL, 
	scanner_customer_token VARCHAR NOT NULL, 
	scanner_poll_url VARCHAR NOT NULL, 
	scanner_status VARCHAR NOT NULL, 
	scanner_response_json VARCHAR NOT NULL, 
	scan_url VARCHAR NOT NULL, 
	scan_expires_at VARCHAR NOT NULL, 
	scanner_submit_attempts INTEGER NOT NULL, 
	scanner_compensation_attempted BOOLEAN NOT NULL, 
	scanner_poll_failures INTEGER NOT NULL, 
	scanner_recovery_reason VARCHAR NOT NULL, 
	scanner_recovery_check_count INTEGER NOT NULL, 
	scanner_recovery_started_at DATETIME, 
	scanner_recovery_next_check_at DATETIME, 
	scanner_recovery_deadline_at DATETIME, 
	scanner_processing_started_at DATETIME, 
	scanner_deadline_at DATETIME, 
	plus_status VARCHAR NOT NULL, 
	final_result VARCHAR NOT NULL, 
	completion_source VARCHAR NOT NULL, 
	plus_check_count INTEGER NOT NULL, 
	plus_check_started_at DATETIME, 
	plus_next_check_at DATETIME, 
	plus_check_deadline_at DATETIME, 
	plus_check_paused_at DATETIME, 
	codex_post_action_armed BOOLEAN NOT NULL, 
	codex_task_id VARCHAR NOT NULL, 
	codex_attempt_count INTEGER NOT NULL, 
	codex_interrupted_retry_count INTEGER NOT NULL, 
	codex_skipped_at DATETIME, 
	codex_enqueue_error VARCHAR NOT NULL, 
	codex_push_task_id VARCHAR NOT NULL, 
	codex_push_attempt_count INTEGER NOT NULL, 
	codex_push_skip_reason VARCHAR NOT NULL, 
	codex_push_enqueue_error VARCHAR NOT NULL, 
	codex_post_action_done_at DATETIME, 
	last_error_code VARCHAR NOT NULL, 
	last_error_message VARCHAR NOT NULL, 
	events_json VARCHAR NOT NULL, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	completed_at DATETIME, 
	archived_at DATETIME, 
	archive_reason VARCHAR NOT NULL, 
	archive_disposition VARCHAR NOT NULL, 
	purged_at DATETIME, 
	PRIMARY KEY (id), 
	CONSTRAINT uq_kakao_pipelines_account UNIQUE (account_id), 
	FOREIGN KEY(account_id) REFERENCES accounts (id) ON DELETE CASCADE
);

CREATE TABLE mailbox_account_links (
	id INTEGER NOT NULL, 
	resource_id INTEGER NOT NULL, 
	allocation_id VARCHAR NOT NULL, 
	account_id INTEGER, 
	account_id_snapshot INTEGER NOT NULL, 
	account_email VARCHAR NOT NULL, 
	platform VARCHAR NOT NULL, 
	linked_at DATETIME NOT NULL, 
	archived_at DATETIME, 
	PRIMARY KEY (id), 
	CONSTRAINT uq_mailbox_account_links_resource UNIQUE (resource_id), 
	CONSTRAINT uq_mailbox_account_links_allocation UNIQUE (allocation_id), 
	CONSTRAINT uq_mailbox_account_links_account UNIQUE (account_id), 
	FOREIGN KEY(resource_id) REFERENCES mailbox_resources (id), 
	FOREIGN KEY(allocation_id) REFERENCES mailbox_allocations (id), 
	FOREIGN KEY(account_id) REFERENCES accounts (id)
);

CREATE TABLE mailbox_allocations (
	id VARCHAR NOT NULL, 
	resource_id INTEGER NOT NULL, 
	attempt_id VARCHAR NOT NULL, 
	task_id VARCHAR NOT NULL, 
	subtask_id VARCHAR NOT NULL, 
	platform VARCHAR NOT NULL, 
	status VARCHAR NOT NULL, 
	reason VARCHAR NOT NULL, 
	account_id INTEGER, 
	started_at DATETIME NOT NULL, 
	finished_at DATETIME, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (id), 
	CONSTRAINT uq_mailbox_allocations_attempt UNIQUE (attempt_id), 
	FOREIGN KEY(resource_id) REFERENCES mailbox_resources (id), 
	FOREIGN KEY(account_id) REFERENCES accounts (id)
);

CREATE TABLE mailbox_provider_accounts (
	id INTEGER NOT NULL, 
	provider_name VARCHAR NOT NULL, 
	login_identifier VARCHAR NOT NULL, 
	display_name VARCHAR NOT NULL, 
	credentials_json VARCHAR NOT NULL, 
	metadata_json VARCHAR NOT NULL, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (id), 
	CONSTRAINT uq_mailbox_provider_accounts_login UNIQUE (provider_name, login_identifier)
);

CREATE TABLE mailbox_resources (
	id INTEGER NOT NULL, 
	provider_account_id INTEGER NOT NULL, 
	provider_name VARCHAR NOT NULL, 
	resource_identifier VARCHAR NOT NULL, 
	address VARCHAR NOT NULL, 
	parent_address VARCHAR NOT NULL, 
	status VARCHAR NOT NULL, 
	provider_resource_json VARCHAR NOT NULL, 
	metadata_json VARCHAR NOT NULL, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (id), 
	CONSTRAINT uq_mailbox_resources_provider_identifier UNIQUE (provider_name, resource_identifier), 
	CONSTRAINT uq_mailbox_resources_provider_address UNIQUE (provider_name, address), 
	FOREIGN KEY(provider_account_id) REFERENCES mailbox_provider_accounts (id)
);

CREATE TABLE provider_accounts (
	id INTEGER NOT NULL, 
	account_id INTEGER NOT NULL, 
	provider_type VARCHAR NOT NULL, 
	provider_name VARCHAR NOT NULL, 
	login_identifier VARCHAR NOT NULL, 
	display_name VARCHAR NOT NULL, 
	credentials_json VARCHAR NOT NULL, 
	metadata_json VARCHAR NOT NULL, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (id), 
	FOREIGN KEY(account_id) REFERENCES accounts (id) ON DELETE CASCADE
);

CREATE TABLE provider_definitions (
	id INTEGER NOT NULL, 
	provider_type VARCHAR NOT NULL, 
	provider_key VARCHAR NOT NULL, 
	label VARCHAR NOT NULL, 
	description VARCHAR NOT NULL, 
	driver_type VARCHAR NOT NULL, 
	default_auth_mode VARCHAR NOT NULL, 
	enabled BOOLEAN NOT NULL, 
	is_builtin BOOLEAN NOT NULL, 
	category VARCHAR NOT NULL, 
	auth_modes_json VARCHAR NOT NULL, 
	fields_json VARCHAR NOT NULL, 
	metadata_json VARCHAR NOT NULL, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (id), 
	CONSTRAINT uq_provider_definitions_type_key UNIQUE (provider_type, provider_key)
);

CREATE TABLE provider_resources (
	id INTEGER NOT NULL, 
	account_id INTEGER NOT NULL, 
	provider_type VARCHAR NOT NULL, 
	provider_name VARCHAR NOT NULL, 
	resource_type VARCHAR NOT NULL, 
	resource_identifier VARCHAR NOT NULL, 
	handle VARCHAR NOT NULL, 
	display_name VARCHAR NOT NULL, 
	metadata_json VARCHAR NOT NULL, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (id), 
	FOREIGN KEY(account_id) REFERENCES accounts (id) ON DELETE CASCADE
);

CREATE TABLE provider_settings (
	id INTEGER NOT NULL, 
	provider_type VARCHAR NOT NULL, 
	provider_key VARCHAR NOT NULL, 
	display_name VARCHAR NOT NULL, 
	auth_mode VARCHAR NOT NULL, 
	enabled BOOLEAN NOT NULL, 
	is_default BOOLEAN NOT NULL, 
	config_json VARCHAR NOT NULL, 
	auth_json VARCHAR NOT NULL, 
	metadata_json VARCHAR NOT NULL, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (id), 
	CONSTRAINT uq_provider_settings_type_key UNIQUE (provider_type, provider_key)
);

CREATE TABLE proxies (
	id INTEGER NOT NULL, 
	url VARCHAR NOT NULL, 
	region VARCHAR NOT NULL, 
	success_count INTEGER NOT NULL, 
	fail_count INTEGER NOT NULL, 
	is_active BOOLEAN NOT NULL, 
	last_checked DATETIME, 
	PRIMARY KEY (id), 
	UNIQUE (url)
);

CREATE TABLE task_events (
	id INTEGER NOT NULL, 
	task_id VARCHAR NOT NULL, 
	type VARCHAR NOT NULL, 
	level VARCHAR NOT NULL, 
	message VARCHAR NOT NULL, 
	detail_json VARCHAR NOT NULL, 
	created_at DATETIME NOT NULL, 
	PRIMARY KEY (id)
);

CREATE TABLE tasks (
	id VARCHAR NOT NULL, 
	type VARCHAR NOT NULL, 
	platform VARCHAR NOT NULL, 
	status VARCHAR NOT NULL, 
	payload_json VARCHAR NOT NULL, 
	result_json VARCHAR NOT NULL, 
	progress_current INTEGER NOT NULL, 
	progress_total INTEGER NOT NULL, 
	success_count INTEGER NOT NULL, 
	error_count INTEGER NOT NULL, 
	error VARCHAR NOT NULL, 
	started_at DATETIME, 
	finished_at DATETIME, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (id)
);

CREATE TABLE workflow_batches (
	id VARCHAR NOT NULL, 
	definition_key VARCHAR NOT NULL, 
	definition_version INTEGER NOT NULL, 
	name VARCHAR NOT NULL, 
	status VARCHAR NOT NULL, 
	total INTEGER NOT NULL, 
	concurrency INTEGER NOT NULL, 
	input_json VARCHAR NOT NULL, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (id)
);

CREATE TABLE workflow_definitions (
	id INTEGER NOT NULL, 
	"key" VARCHAR NOT NULL, 
	version INTEGER NOT NULL, 
	name VARCHAR NOT NULL, 
	description VARCHAR NOT NULL, 
	enabled BOOLEAN NOT NULL, 
	definition_json VARCHAR NOT NULL, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (id), 
	CONSTRAINT uq_workflow_definition_version UNIQUE ("key", version)
);

CREATE TABLE workflow_events (
	id INTEGER NOT NULL, 
	workflow_run_id VARCHAR NOT NULL, 
	step_id VARCHAR NOT NULL, 
	type VARCHAR NOT NULL, 
	level VARCHAR NOT NULL, 
	message VARCHAR NOT NULL, 
	detail_json VARCHAR NOT NULL, 
	created_at DATETIME NOT NULL, 
	PRIMARY KEY (id), 
	FOREIGN KEY(workflow_run_id) REFERENCES workflow_runs (id) ON DELETE CASCADE
);

CREATE TABLE workflow_input_presets (
	id INTEGER NOT NULL, 
	definition_key VARCHAR NOT NULL, 
	definition_version INTEGER NOT NULL, 
	name VARCHAR NOT NULL, 
	is_default BOOLEAN NOT NULL, 
	is_last_used BOOLEAN NOT NULL, 
	input_json VARCHAR NOT NULL, 
	launch_mode VARCHAR NOT NULL, 
	batch_concurrency INTEGER NOT NULL, 
	batch_count INTEGER NOT NULL, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (id), 
	CONSTRAINT uq_workflow_input_preset_name UNIQUE (definition_key, name)
);

CREATE TABLE workflow_runs (
	id VARCHAR NOT NULL, 
	batch_id VARCHAR NOT NULL, 
	batch_item_index INTEGER NOT NULL, 
	definition_key VARCHAR NOT NULL, 
	definition_version INTEGER NOT NULL, 
	name VARCHAR NOT NULL, 
	status VARCHAR NOT NULL, 
	input_json VARCHAR NOT NULL, 
	context_json VARCHAR NOT NULL, 
	output_json VARCHAR NOT NULL, 
	definition_json VARCHAR NOT NULL, 
	metadata_json VARCHAR NOT NULL, 
	current_step_id VARCHAR NOT NULL, 
	error VARCHAR NOT NULL, 
	cancellation_requested_at DATETIME, 
	started_at DATETIME, 
	finished_at DATETIME, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (id)
);

CREATE TABLE workflow_step_runs (
	id VARCHAR NOT NULL, 
	workflow_run_id VARCHAR NOT NULL, 
	step_id VARCHAR NOT NULL, 
	name VARCHAR NOT NULL, 
	adapter_key VARCHAR NOT NULL, 
	status VARCHAR NOT NULL, 
	attempt INTEGER NOT NULL, 
	max_attempts INTEGER NOT NULL, 
	input_json VARCHAR NOT NULL, 
	output_json VARCHAR NOT NULL, 
	error_json VARCHAR NOT NULL, 
	external_ref VARCHAR NOT NULL, 
	idempotency_key VARCHAR NOT NULL, 
	next_run_at DATETIME, 
	timeout_at DATETIME, 
	started_at DATETIME, 
	finished_at DATETIME, 
	created_at DATETIME NOT NULL, 
	updated_at DATETIME NOT NULL, 
	PRIMARY KEY (id), 
	CONSTRAINT uq_workflow_run_step UNIQUE (workflow_run_id, step_id), 
	FOREIGN KEY(workflow_run_id) REFERENCES workflow_runs (id) ON DELETE CASCADE
);

CREATE INDEX ix_account_auth_credentials_account_id ON account_auth_credentials (account_id);

CREATE INDEX ix_account_auth_credentials_account_scope ON account_auth_credentials (account_id, scope);

CREATE INDEX ix_account_auth_credentials_credential_type ON account_auth_credentials (credential_type);

CREATE INDEX ix_account_auth_credentials_key ON account_auth_credentials ("key");

CREATE INDEX ix_account_auth_credentials_provider_name ON account_auth_credentials (provider_name);

CREATE INDEX ix_account_auth_credentials_scope ON account_auth_credentials (scope);

CREATE INDEX ix_account_codex_auth_codex_account_id ON account_codex_auth (codex_account_id);

CREATE INDEX ix_account_codex_auth_codex_email ON account_codex_auth (codex_email);

CREATE INDEX ix_account_codex_auth_codex_plan_type ON account_codex_auth (codex_plan_type);

CREATE INDEX ix_account_codex_auth_has_access_token ON account_codex_auth (has_access_token);

CREATE INDEX ix_account_codex_auth_has_refresh_token ON account_codex_auth (has_refresh_token);

CREATE INDEX ix_account_push_deliveries_account_id ON account_push_deliveries (account_id);

CREATE INDEX ix_account_push_deliveries_payload_format ON account_push_deliveries (payload_format);

CREATE INDEX ix_account_push_deliveries_status ON account_push_deliveries (status);

CREATE INDEX ix_account_push_deliveries_target_key ON account_push_deliveries (target_key);

CREATE INDEX ix_account_push_delivery_status ON account_push_deliveries (target_key, status);

CREATE INDEX ix_account_security_profile_mfa_enabled ON account_security_profile (mfa_enabled);

CREATE INDEX ix_account_security_profile_phone_bound ON account_security_profile (phone_bound);

CREATE INDEX ix_account_status_display_status ON account_status (display_status);

CREATE INDEX ix_account_status_invalid_check_count ON account_status (invalid_check_count);

CREATE INDEX ix_account_status_lifecycle_status ON account_status (lifecycle_status);

CREATE INDEX ix_account_status_validity_status ON account_status (validity_status);

CREATE INDEX ix_account_subscription_plan_state ON account_subscription (plan_state);

CREATE INDEX ix_account_subscription_plan_type ON account_subscription (plan_type);

CREATE INDEX ix_account_traffic_events_account_created ON account_traffic_events (account_id, created_at, id);

CREATE INDEX ix_account_traffic_events_account_id ON account_traffic_events (account_id);

CREATE INDEX ix_account_traffic_events_created_at ON account_traffic_events (created_at);

CREATE INDEX ix_account_traffic_events_egress_mode ON account_traffic_events (egress_mode);

CREATE INDEX ix_account_traffic_events_stage ON account_traffic_events (stage);

CREATE INDEX ix_account_traffic_events_task_created ON account_traffic_events (task_id, created_at);

CREATE INDEX ix_account_traffic_events_task_id ON account_traffic_events (task_id);

CREATE INDEX ix_account_usage_snapshot_account_id ON account_usage_snapshot (account_id);

CREATE INDEX ix_account_usage_snapshot_account_provider_checked ON account_usage_snapshot (account_id, provider, checked_at);

CREATE INDEX ix_account_usage_snapshot_checked_at ON account_usage_snapshot (checked_at);

CREATE INDEX ix_account_usage_snapshot_limit_reached ON account_usage_snapshot (limit_reached);

CREATE INDEX ix_account_usage_snapshot_plan_type ON account_usage_snapshot (plan_type);

CREATE INDEX ix_account_usage_snapshot_provider ON account_usage_snapshot (provider);

CREATE INDEX ix_accounts_email ON accounts (email);

CREATE INDEX ix_accounts_platform ON accounts (platform);

CREATE INDEX ix_accounts_platform_created_id ON accounts (platform, created_at, id);

CREATE INDEX ix_kakao_pipelines_account_id ON kakao_pipelines (account_id);

CREATE INDEX ix_kakao_pipelines_archive_purged ON kakao_pipelines (archived_at, purged_at);

CREATE INDEX ix_kakao_pipelines_archive_state_updated ON kakao_pipelines (archived_at, state, final_result, updated_at, id);

CREATE INDEX ix_kakao_pipelines_scanner_setting_id ON kakao_pipelines (scanner_setting_id);

CREATE INDEX ix_kakao_pipelines_state ON kakao_pipelines (state);

CREATE INDEX ix_kakao_pipelines_supplier_setting_id ON kakao_pipelines (supplier_setting_id);

CREATE INDEX ix_mailbox_account_links_account_id ON mailbox_account_links (account_id);

CREATE INDEX ix_mailbox_account_links_account_id_snapshot ON mailbox_account_links (account_id_snapshot);

CREATE INDEX ix_mailbox_account_links_allocation_id ON mailbox_account_links (allocation_id);

CREATE INDEX ix_mailbox_account_links_platform ON mailbox_account_links (platform);

CREATE INDEX ix_mailbox_account_links_resource_id ON mailbox_account_links (resource_id);

CREATE INDEX ix_mailbox_allocations_account_id ON mailbox_allocations (account_id);

CREATE INDEX ix_mailbox_allocations_attempt_id ON mailbox_allocations (attempt_id);

CREATE INDEX ix_mailbox_allocations_latest ON mailbox_allocations (resource_id, started_at, id);

CREATE INDEX ix_mailbox_allocations_platform ON mailbox_allocations (platform);

CREATE INDEX ix_mailbox_allocations_resource_id ON mailbox_allocations (resource_id);

CREATE INDEX ix_mailbox_allocations_status ON mailbox_allocations (status);

CREATE INDEX ix_mailbox_allocations_task_id ON mailbox_allocations (task_id);

CREATE INDEX ix_mailbox_provider_accounts_login_identifier ON mailbox_provider_accounts (login_identifier);

CREATE INDEX ix_mailbox_provider_accounts_provider_name ON mailbox_provider_accounts (provider_name);

CREATE INDEX ix_mailbox_resources_address ON mailbox_resources (address);

CREATE INDEX ix_mailbox_resources_provider_account_id ON mailbox_resources (provider_account_id);

CREATE INDEX ix_mailbox_resources_provider_name ON mailbox_resources (provider_name);

CREATE INDEX ix_mailbox_resources_resource_identifier ON mailbox_resources (resource_identifier);

CREATE INDEX ix_mailbox_resources_status ON mailbox_resources (status);

CREATE INDEX ix_mailbox_resources_updated_id ON mailbox_resources (updated_at, id);

CREATE INDEX ix_provider_accounts_account_id ON provider_accounts (account_id);

CREATE INDEX ix_provider_accounts_login_identifier ON provider_accounts (login_identifier);

CREATE INDEX ix_provider_accounts_provider_name ON provider_accounts (provider_name);

CREATE INDEX ix_provider_accounts_provider_type ON provider_accounts (provider_type);

CREATE INDEX ix_provider_definitions_provider_key ON provider_definitions (provider_key);

CREATE INDEX ix_provider_definitions_provider_type ON provider_definitions (provider_type);

CREATE INDEX ix_provider_resources_account_id ON provider_resources (account_id);

CREATE INDEX ix_provider_resources_provider_name ON provider_resources (provider_name);

CREATE INDEX ix_provider_resources_provider_type ON provider_resources (provider_type);

CREATE INDEX ix_provider_resources_resource_identifier ON provider_resources (resource_identifier);

CREATE INDEX ix_provider_resources_resource_type ON provider_resources (resource_type);

CREATE INDEX ix_provider_settings_provider_key ON provider_settings (provider_key);

CREATE INDEX ix_provider_settings_provider_type ON provider_settings (provider_type);

CREATE INDEX ix_task_events_task_id ON task_events (task_id);

CREATE INDEX ix_task_events_type ON task_events (type);

CREATE INDEX ix_tasks_created_id ON tasks (created_at, id);

CREATE INDEX ix_tasks_platform ON tasks (platform);

CREATE INDEX ix_tasks_status ON tasks (status);

CREATE INDEX ix_tasks_type ON tasks (type);

CREATE INDEX ix_workflow_batches_definition_key ON workflow_batches (definition_key);

CREATE INDEX ix_workflow_batches_definition_version ON workflow_batches (definition_version);

CREATE INDEX ix_workflow_batches_status ON workflow_batches (status);

CREATE INDEX ix_workflow_definitions_enabled ON workflow_definitions (enabled);

CREATE INDEX ix_workflow_definitions_key ON workflow_definitions ("key");

CREATE INDEX ix_workflow_definitions_version ON workflow_definitions (version);

CREATE INDEX ix_workflow_events_step_id ON workflow_events (step_id);

CREATE INDEX ix_workflow_events_type ON workflow_events (type);

CREATE INDEX ix_workflow_events_workflow_run_id ON workflow_events (workflow_run_id);

CREATE INDEX ix_workflow_input_presets_definition_key ON workflow_input_presets (definition_key);

CREATE INDEX ix_workflow_input_presets_definition_version ON workflow_input_presets (definition_version);

CREATE INDEX ix_workflow_input_presets_is_default ON workflow_input_presets (is_default);

CREATE INDEX ix_workflow_input_presets_is_last_used ON workflow_input_presets (is_last_used);

CREATE INDEX ix_workflow_runs_batch_id ON workflow_runs (batch_id);

CREATE INDEX ix_workflow_runs_batch_item_index ON workflow_runs (batch_item_index);

CREATE INDEX ix_workflow_runs_definition_key ON workflow_runs (definition_key);

CREATE INDEX ix_workflow_runs_definition_version ON workflow_runs (definition_version);

CREATE INDEX ix_workflow_runs_status ON workflow_runs (status);

CREATE INDEX ix_workflow_step_runs_adapter_key ON workflow_step_runs (adapter_key);

CREATE INDEX ix_workflow_step_runs_external_ref ON workflow_step_runs (external_ref);

CREATE INDEX ix_workflow_step_runs_idempotency_key ON workflow_step_runs (idempotency_key);

CREATE INDEX ix_workflow_step_runs_next_run_at ON workflow_step_runs (next_run_at);

CREATE INDEX ix_workflow_step_runs_status ON workflow_step_runs (status);

CREATE INDEX ix_workflow_step_runs_step_id ON workflow_step_runs (step_id);

CREATE INDEX ix_workflow_step_runs_workflow_run_id ON workflow_step_runs (workflow_run_id);

CREATE INDEX ix_workflow_steps_due ON workflow_step_runs (status, next_run_at);

CREATE UNIQUE INDEX uq_mailbox_allocations_active_resource ON mailbox_allocations (resource_id) WHERE status = 'active';