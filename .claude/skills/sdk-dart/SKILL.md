---
name: sdk-dart
description: Where the Flutter SDK lives now (GetStream/stream-agents-flutter). Read before changing the Flutter SDK or adding a Dart client for a new endpoint.
---

# Dart SDK

The Flutter SDK (`stream_agents_core`, `stream_agents_ui` and `stream_agents_voice` on pub.dev), its sample apps (`flutter_demo`, `flutter_assistant`) and its widgetbook live in [GetStream/stream-agents-flutter](https://github.com/GetStream/stream-agents-flutter), and it is released from there.

From this repository:

- A Dart change, including the Dart half of a cross-SDK feature in the [sdk](../sdk/SKILL.md) skill, is a pull request in GetStream/stream-agents-flutter.
- A spec change is checked here against `acceleration/api/client-operations/dart.txt`, the operations the Flutter SDK calls (`client-sdks.yml`). Keep the list in step with `operations` and `sockets` in that repository's `packages/stream_agents_core/tool/generate.dart`.
