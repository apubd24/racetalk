import 'package:material_ui/material_ui.dart';
import 'package:sip_ua/sip_ua.dart';

import '../main.dart' show sip;
import '../store.dart';

/// Softphone: registration status, dial pad and the in-call controls.
class PhoneScreen extends StatefulWidget {
  const PhoneScreen({super.key, required this.onReset});
  final VoidCallback onReset;
  @override
  State<PhoneScreen> createState() => _PhoneScreenState();
}

class _PhoneScreenState extends State<PhoneScreen> {
  final number = TextEditingController();

  @override
  void initState() {
    super.initState();
    sip.addListener(_changed);
  }

  @override
  void dispose() {
    sip.removeListener(_changed);
    super.dispose();
  }

  void _changed() => setState(() {});

  @override
  Widget build(BuildContext context) {
    final inCall = sip.current != null;
    return inCall ? _callView(context) : _dialView(context);
  }

  Widget _status(BuildContext context) {
    final ok = sip.registered;
    return ListTile(
      leading: Icon(Icons.circle, size: 14, color: ok ? Colors.green : Colors.orange),
      title: Text('Extension ${sip.account?.extension ?? ''}'),
      subtitle: Text(ok ? 'Ready for calls' : (sip.lastError ?? 'Connecting…')),
      trailing: PopupMenuButton<String>(
        onSelected: (v) async {
          if (v == 'reset') {
            sip.stop();
            await Store.clearSip();
            widget.onReset();
          }
        },
        itemBuilder: (_) => const [PopupMenuItem(value: 'reset', child: Text('Remove this phone setup'))],
      ),
    );
  }

  Widget _dialView(BuildContext context) {
    const keys = ['1', '2', '3', '4', '5', '6', '7', '8', '9', '*', '0', '#'];
    return Column(children: [
      _status(context),
      const Spacer(),
      Padding(
        padding: const EdgeInsets.symmetric(horizontal: 32),
        child: TextField(
          controller: number,
          textAlign: TextAlign.center,
          style: Theme.of(context).textTheme.headlineMedium,
          keyboardType: TextInputType.phone,
          decoration: const InputDecoration(border: InputBorder.none, hintText: 'Number or extension'),
        ),
      ),
      GridView.count(
        shrinkWrap: true,
        crossAxisCount: 3,
        padding: const EdgeInsets.symmetric(horizontal: 48),
        childAspectRatio: 1.5,
        children: [
          for (final k in keys)
            TextButton(
              onPressed: () => setState(() => number.text += k),
              child: Text(k, style: Theme.of(context).textTheme.headlineSmall),
            ),
        ],
      ),
      Row(mainAxisAlignment: MainAxisAlignment.center, children: [
        const SizedBox(width: 56),
        FloatingActionButton.large(
          heroTag: 'call',
          backgroundColor: Colors.green,
          onPressed: sip.registered && number.text.isNotEmpty ? () => sip.dial(number.text) : null,
          child: const Icon(Icons.call, color: Colors.white),
        ),
        IconButton(
          icon: const Icon(Icons.backspace_outlined),
          onPressed: () => setState(() {
            if (number.text.isNotEmpty) number.text = number.text.substring(0, number.text.length - 1);
          }),
        ),
      ]),
      const SizedBox(height: 24),
    ]);
  }

  Widget _callView(BuildContext context) {
    final c = sip.current!;
    final incoming = c.direction.toUpperCase() == 'INCOMING';
    final ringing = sip.callState == CallStateEnum.CALL_INITIATION || sip.callState == CallStateEnum.PROGRESS || sip.callState == CallStateEnum.CONNECTING;
    final label = switch (sip.callState) {
      CallStateEnum.CONFIRMED || CallStateEnum.ACCEPTED || CallStateEnum.STREAM || CallStateEnum.UNMUTED || CallStateEnum.MUTED => 'Connected',
      CallStateEnum.HOLD => 'On hold',
      _ => incoming ? 'Incoming call' : 'Calling…',
    };
    return Column(children: [
      const Spacer(),
      Text(c.remote_display_name?.isNotEmpty == true ? c.remote_display_name! : (c.remote_identity ?? ''),
          style: Theme.of(context).textTheme.headlineMedium),
      const SizedBox(height: 8),
      Text(label),
      const Spacer(),
      if (!(incoming && ringing))
        Wrap(spacing: 24, children: [
          IconButton.filledTonal(iconSize: 32, icon: Icon(sip.muted ? Icons.mic_off : Icons.mic), onPressed: sip.toggleMute),
          IconButton.filledTonal(iconSize: 32, icon: Icon(sip.held ? Icons.play_arrow : Icons.pause), onPressed: sip.toggleHold),
          IconButton.filledTonal(iconSize: 32, icon: const Icon(Icons.dialpad), onPressed: () => _dtmfSheet(context)),
        ]),
      const SizedBox(height: 32),
      Row(mainAxisAlignment: MainAxisAlignment.spaceEvenly, children: [
        if (incoming && ringing)
          FloatingActionButton.large(heroTag: 'ans', backgroundColor: Colors.green, onPressed: sip.answer, child: const Icon(Icons.call, color: Colors.white)),
        FloatingActionButton.large(heroTag: 'end', backgroundColor: Colors.red, onPressed: sip.hangup, child: const Icon(Icons.call_end, color: Colors.white)),
      ]),
      const SizedBox(height: 48),
    ]);
  }

  void _dtmfSheet(BuildContext context) {
    showModalBottomSheet(
      context: context,
      builder: (_) => GridView.count(
        shrinkWrap: true,
        crossAxisCount: 3,
        childAspectRatio: 1.8,
        children: [
          for (final k in ['1', '2', '3', '4', '5', '6', '7', '8', '9', '*', '0', '#'])
            TextButton(onPressed: () => sip.dtmf(k), child: Text(k, style: Theme.of(context).textTheme.headlineSmall)),
        ],
      ),
    );
  }
}
