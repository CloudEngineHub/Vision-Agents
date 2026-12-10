// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:flutter_demo/voice_view.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:stream_agents_voice/stream_agents_voice.dart';

void main() {
  testWidgets('DemoVoiceView renders orb visualizer and idle Talk button', (
    tester,
  ) async {
    final agents = StreamAgents(
      url: Uri.parse('http://127.0.0.1:1'),
      customerId: 'examples',
    );
    final voice = VoiceController.standalone(
      agents: agents,
      agent: 'demo',
    );

    await tester.pumpWidget(
      _testApp(DemoVoiceView(style: VoiceVisual.glow, voice: voice)),
    );
    await tester.pump();

    expect(find.byType(VoiceView), findsOneWidget);
    expect(find.byType(VoiceGlow), findsOneWidget);
    expect(find.byType(VoiceWave), findsNothing);
    expect(find.text('Talk to the agent'), findsOneWidget);

    await tester.pumpWidget(const SizedBox.shrink());
    voice.dispose();
    agents.close();
  });

  testWidgets(
    'DemoVoiceView switches to wave visualizer for VoiceVisual.wave',
    (tester) async {
      final agents = StreamAgents(
        url: Uri.parse('http://127.0.0.1:1'),
        customerId: 'examples',
      );
      final voice = VoiceController.standalone(
        agents: agents,
        agent: 'demo',
      );

      await tester.pumpWidget(
        _testApp(DemoVoiceView(style: VoiceVisual.wave, voice: voice)),
      );
      await tester.pump();

      expect(find.byType(VoiceWave), findsOneWidget);
      expect(find.byType(VoiceGlow), findsNothing);
      expect(find.text('Talk to the agent'), findsOneWidget);

      await tester.pumpWidget(const SizedBox.shrink());
      voice.dispose();
      agents.close();
    },
  );

  testWidgets(
    'VoiceStyleSheet displays Orb and Wave options and reports selection',
    (tester) async {
      VoiceVisual? selected;

      await tester.pumpWidget(
        _testApp(
          Align(
            alignment: Alignment.bottomCenter,
            child: SizedBox(
              width: 400,
              child: VoiceStyleSheet(
                style: VoiceVisual.glow,
                onChanged: (style) => selected = style,
              ),
            ),
          ),
        ),
      );
      await tester.pump();

      expect(find.text('Voice style'), findsOneWidget);
      expect(find.text('Orb'), findsOneWidget);
      expect(find.text('Wave'), findsOneWidget);

      await tester.tap(find.text('Wave'));
      await tester.pump();

      expect(selected, VoiceVisual.wave);

      await tester.pumpWidget(const SizedBox.shrink());
    },
  );
}

Widget _testApp(Widget body) => MaterialApp(
  theme: AITheme.light().toThemeData(),
  home: Scaffold(body: body),
);
