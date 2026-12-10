// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:flutter_demo/chat_view.dart';
import 'package:flutter_demo/main.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:stream_agents_voice/stream_agents_voice.dart';

void main() {
  testWidgets(
    'ChatView renders AgentSessionView with regular empty notice and starters',
    (tester) async {
      final agents = StreamAgents(
        url: Uri.parse('http://127.0.0.1:1'),
        customerId: 'examples',
        user: const StreamUser(id: 'demo-caller'),
        token: () async => 'token',
      );
      final controller = AgentSessionController(
        agents: agents,
        agent: 'demo',
        autoOpen: false,
      );

      await tester.pumpWidget(_testApp(ChatView(controller: controller)));
      await tester.pump();

      expect(find.byType(AgentSessionView), findsOneWidget);
      expect(find.byType(SuggestionsView), findsOneWidget);
      expect(find.text('Ask about an order'), findsOneWidget);
      expect(
        find.text('Orders A-1042 and A-1043 are on this account.'),
        findsOneWidget,
      );
      expect(find.text('Where is order A-1042?'), findsOneWidget);

      await tester.pumpWidget(const SizedBox.shrink());
      await controller.close();
      controller.dispose();
      agents.close();
    },
  );

  testWidgets(
    'ChatView renders incognito empty notice when incognito is true',
    (tester) async {
      final agents = StreamAgents(
        url: Uri.parse('http://127.0.0.1:1'),
        customerId: 'examples',
        user: const StreamUser(id: 'demo-caller'),
        token: () async => 'token',
      );
      final controller = AgentSessionController(
        agents: agents,
        agent: 'demo',
        options: const SessionOptions(incognito: true),
        autoOpen: false,
      );

      await tester.pumpWidget(
        _testApp(ChatView(incognito: true, controller: controller)),
      );
      await tester.pump();

      expect(find.text('Incognito chat'), findsOneWidget);
      expect(
        find.text(
          'This conversation is not kept. Ask about order A-1042 or A-1043.',
        ),
        findsOneWidget,
      );

      await tester.pumpWidget(const SizedBox.shrink());
      await controller.close();
      controller.dispose();
      agents.close();
    },
  );

  testWidgets(
    'FlutterDemoApp prompts for STREAM_API_KEY when none is configured',
    (tester) async {
      await tester.pumpWidget(const FlutterDemoApp());
      await tester.pump();

      expect(find.text('Larkspur support'), findsOneWidget);
      expect(find.text('No Stream key yet'), findsOneWidget);

      await tester.pumpWidget(const SizedBox.shrink());
    },
  );
}

Widget _testApp(Widget body) => MaterialApp(
  theme: AITheme.light().toThemeData(),
  home: Scaffold(body: body),
);
