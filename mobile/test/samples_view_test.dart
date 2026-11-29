import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:pulse_mesh_mobile/main.dart';

void main() {
  for (final scenario in [
    (
      name: 'removed device resets to all devices',
      devices: ['pump-02'],
      status: 200,
      selected: null,
      visible: 'pump-02 · vibration_rms',
      empty: false,
    ),
    (
      name: 'empty response resets selection',
      devices: <String>[],
      status: 200,
      selected: null,
      visible: null,
      empty: true,
    ),
    (
      name: 'retained device keeps selection',
      devices: ['motor-01', 'pump-02'],
      status: 200,
      selected: 'motor-01',
      visible: 'motor-01 · vibration_rms',
      empty: false,
    ),
    (
      name: 'failed refresh preserves selection and cached samples',
      devices: <String>[],
      status: 503,
      selected: 'motor-01',
      visible: 'motor-01 · vibration_rms',
      empty: false,
    ),
  ]) {
    testWidgets(scenario.name, (tester) async {
      var requests = 0;
      final client = MockClient((request) async {
        expect(request.url.path, '/api/v1/samples');
        requests++;
        if (requests > 1 && scenario.status != 200) {
          return http.Response('{"error":"storage unavailable"}', scenario.status);
        }
        final devices = requests == 1 ? ['motor-01', 'pump-02'] : scenario.devices;
        return http.Response(
          jsonEncode([
            for (final device in devices)
              {
                'device_id': device,
                'metric': 'vibration_rms',
                'value': 1.25,
                'level': 'normal',
                'ts': '2026-11-29T00:00:00Z',
              },
          ]),
          200,
          headers: {'content-type': 'application/json'},
        );
      });
      addTearDown(client.close);

      await http.runWithClient(() async {
        await tester.pumpWidget(const MaterialApp(home: SamplesView()));
        await tester.pumpAndSettle();
        await tester.tap(find.descendant(
          of: find.byType(Card),
          matching: find.text('motor-01'),
        ));
        await tester.pumpAndSettle();
        final dropdown = find.byType(DropdownButton<String?>);
        expect(tester.widget<DropdownButton<String?>>(dropdown).value, 'motor-01');
        expect(find.text('pump-02 · vibration_rms'), findsNothing);

        await tester.tap(find.byType(FloatingActionButton));
        await tester.pumpAndSettle();
        expect(requests, 2);
        expect(tester.takeException(), isNull);
        expect(tester.widget<DropdownButton<String?>>(dropdown).value, scenario.selected);
        expect(find.byType(ListTile), scenario.empty ? findsNothing : findsOneWidget);
        if (scenario.visible != null) {
          expect(find.text(scenario.visible!), findsOneWidget);
        }
        if (scenario.empty) {
          expect(find.text('暂无巡检数据'), findsOneWidget);
        }
        expect(
          find.text(scenario.status == 200
              ? '云端 ok · ${scenario.empty ? 0 : 1} 条'
              : '云端 API 503 · 1 条'),
          findsOneWidget,
        );
        await tester.pumpWidget(const SizedBox.shrink());
      }, () => client);
    });
  }
}
