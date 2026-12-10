---
name: sdk-kotlin
description: Where the Kotlin/Android SDK lives now (GetStream/stream-agents-android). Read before changing the Android SDK or adding a Kotlin client for a new endpoint.
---

# Kotlin SDK

The Android SDK (`io.getstream:stream-agents-android-*`, packages `io.getstream.agents.android.*`) and its sample app, Juno, live in [GetStream/stream-agents-android](https://github.com/GetStream/stream-agents-android). Its conventions are its own `sdk-kotlin` skill and `AGENTS.md`, and it is released from there.

From this repository:

- A Kotlin change, including the Kotlin half of a cross-SDK feature in the [sdk](../sdk/SKILL.md) skill, is a pull request in GetStream/stream-agents-android.
- A spec change is checked here against `acceleration/api/client-operations/kotlin.txt`, the operations the Android SDK calls (`client-sdks.yml`). Keep the list in step with `OPERATIONS` and `SOCKETS` in that repository's `generate.py`.
- That repository copies the spec and the router's socket sources into `spec/`, and its daily drift job compares them against `main` here.
