import 'dart:io' show Platform;

import 'package:material_ui/material_ui.dart';
import 'package:mobile_scanner/mobile_scanner.dart';

import '../api.dart';
import '../main.dart' show sip;
import '../store.dart';
import 'owner.dart';

/// First run: scan the QR from the portal (Extensions → App QR) to turn this phone into an
/// extension, or sign in as the account owner.
class WelcomeScreen extends StatelessWidget {
  const WelcomeScreen({super.key, required this.onDone, this.phoneOnly = false});
  final VoidCallback onDone;
  final bool phoneOnly;

  @override
  Widget build(BuildContext context) {
    final t = Theme.of(context).textTheme;
    return Scaffold(
      body: SafeArea(
        child: Padding(
          padding: const EdgeInsets.all(24),
          child: Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [
            const Spacer(),
            Text('raceTalk', style: t.displaySmall?.copyWith(fontWeight: FontWeight.w800)),
            const SizedBox(height: 8),
            Text('Your business phone, call center and AI agent in your pocket.', style: t.titleMedium),
            const Spacer(),
            FilledButton.icon(
              icon: const Icon(Icons.qr_code_scanner),
              label: const Padding(padding: EdgeInsets.all(12), child: Text('Scan QR to set up this phone')),
              onPressed: () async {
                final ok = await Navigator.of(context).push<bool>(MaterialPageRoute(builder: (_) => const ScanScreen()));
                if (ok == true) onDone();
              },
            ),
            const SizedBox(height: 8),
            Text('In the portal open Extensions, then “App QR”.', textAlign: TextAlign.center, style: t.bodySmall),
            if (!phoneOnly) ...[
              const SizedBox(height: 20),
              OutlinedButton(
                child: const Padding(padding: EdgeInsets.all(12), child: Text('Sign in as account owner')),
                onPressed: () => Navigator.of(context).push(MaterialPageRoute(builder: (_) => Scaffold(appBar: AppBar(), body: OwnerLogin(onDone: () {
                      Navigator.of(context).pop();
                      onDone();
                    })))),
              ),
            ],
            const SizedBox(height: 24),
          ]),
        ),
      ),
    );
  }
}

class ScanScreen extends StatefulWidget {
  const ScanScreen({super.key});
  @override
  State<ScanScreen> createState() => _ScanScreenState();
}

class _ScanScreenState extends State<ScanScreen> {
  bool busy = false;
  String? error;

  Future<void> _handle(String raw) async {
    if (busy) return;
    final p = parseProvisionQr(raw);
    if (p == null) {
      setState(() => error = 'This is not a raceTalk setup code.');
      return;
    }
    setState(() {
      busy = true;
      error = null;
    });
    try {
      final body = await Api(p.api).redeemQr(p.token);
      final acc = SipAccount.fromProvision(body, p.api);
      await Store.saveSip(acc);
      await sip.start(acc);
      // Push token registration happens once Firebase/PushKit is configured (see mobile/README.md).
      debugPrint('raceTalk: provisioned ext ${acc.extension} on ${Platform.operatingSystem}');
      if (mounted) Navigator.of(context).pop(true);
    } catch (e) {
      setState(() {
        busy = false;
        error = e.toString();
      });
    }
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(title: const Text('Scan setup QR')),
      body: Stack(children: [
        MobileScanner(onDetect: (c) {
          final v = c.barcodes.isEmpty ? null : c.barcodes.first.rawValue;
          if (v != null) _handle(v);
        }),
        if (busy) const Center(child: CircularProgressIndicator()),
        if (error != null)
          Align(
            alignment: Alignment.bottomCenter,
            child: Container(
              margin: const EdgeInsets.all(16),
              padding: const EdgeInsets.all(12),
              color: Theme.of(context).colorScheme.errorContainer,
              child: Text(error!),
            ),
          ),
      ]),
    );
  }
}
