# Project contract

Keep a single trusted-process RS HTTP plugin which decodes and encodes the zstd-r1 relay. Publish the same plugin ID and secret configuration; the RS host must dispatch only /v1/compress and its descendants. Normal APIs and administration must stay available if the plugin stalls.

Use the pinned public SDK for registration and transport. Never expose a user-chosen origin, change model authorization, log credentials or store production configuration. Only interoperable public specifications and fresh synthetic tests belong here. Build and test an installable archive before pushing a work branch; main and production require separate operator approval.
