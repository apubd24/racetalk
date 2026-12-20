import 'package:material_ui/material_ui.dart';
import 'package:url_launcher/url_launcher.dart';

import '../api.dart';
import '../store.dart';

/// Owner sign-in (same account as the web portal).
class OwnerLogin extends StatefulWidget {
  const OwnerLogin({super.key, required this.onDone});
  final VoidCallback onDone;
  @override
  State<OwnerLogin> createState() => _OwnerLoginState();
}

class _OwnerLoginState extends State<OwnerLogin> {
  final api = TextEditingController(text: 'https://api.racetalk.example');
  final user = TextEditingController();
  final pass = TextEditingController();
  String? error;
  bool busy = false;

  Future<void> _go() async {
    setState(() {
      busy = true;
      error = null;
    });
    try {
      final base = api.text.trim().replaceAll(RegExp(r'/+$'), '');
      final s = await Api(base).login(user.text.trim(), pass.text);
      await Store.saveOwner(s);
      widget.onDone();
    } catch (e) {
      setState(() => error = e.toString());
    } finally {
      if (mounted) setState(() => busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    return ListView(padding: const EdgeInsets.all(24), children: [
      Text('Account sign in', style: Theme.of(context).textTheme.headlineSmall),
      const SizedBox(height: 16),
      TextField(controller: api, decoration: const InputDecoration(labelText: 'Server'), keyboardType: TextInputType.url),
      TextField(controller: user, decoration: const InputDecoration(labelText: 'Username or email'), autofillHints: const [AutofillHints.username]),
      TextField(controller: pass, decoration: const InputDecoration(labelText: 'Password'), obscureText: true, autofillHints: const [AutofillHints.password]),
      if (error != null) Padding(padding: const EdgeInsets.only(top: 12), child: Text(error!, style: TextStyle(color: Theme.of(context).colorScheme.error))),
      const SizedBox(height: 20),
      FilledButton(onPressed: busy ? null : _go, child: const Text('Sign in')),
    ]);
  }
}

/// Owner tools: wallet + minutes, top up, minute packs, agents, campaigns and recent calls.
class OwnerScreen extends StatefulWidget {
  const OwnerScreen({super.key, required this.session, required this.onSignOut});
  final OwnerSession session;
  final VoidCallback onSignOut;
  @override
  State<OwnerScreen> createState() => _OwnerScreenState();
}

class _OwnerScreenState extends State<OwnerScreen> {
  late final Api api = Api(widget.session.apiBase, session: widget.session);
  Map<String, dynamic>? bill, dash;
  List<dynamic> agents = [], campaigns = [], calls = [];
  String? error;

  @override
  void initState() {
    super.initState();
    _load();
  }

  Future<void> _load() async {
    try {
      final r = await Future.wait([api.billing(), api.dashboard(), api.agents(), api.campaigns(), api.cdrs()]);
      setState(() {
        bill = r[0];
        dash = r[1];
        agents = r[2]['agents'] as List<dynamic>;
        campaigns = r[3]['campaigns'] as List<dynamic>;
        calls = (r[4]['cdrs'] as List<dynamic>).take(20).toList();
        error = null;
      });
    } catch (e) {
      setState(() => error = e.toString());
    }
  }

  Future<void> _run(Future<dynamic> Function() f, String ok) async {
    try {
      await f();
      if (mounted) ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(ok)));
      _load();
    } catch (e) {
      if (mounted) ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(e.toString())));
    }
  }

  Future<void> _topUp() async {
    final amount = TextEditingController(text: '1000');
    final methods = (bill?['payment_methods'] as List<dynamic>? ?? []).cast<String>();
    String gw = methods.isEmpty ? '' : methods.first;
    final go = await showDialog<bool>(
      context: context,
      builder: (c) => StatefulBuilder(builder: (c, set) => AlertDialog(
            title: const Text('Top up wallet'),
            content: Column(mainAxisSize: MainAxisSize.min, children: [
              TextField(controller: amount, keyboardType: TextInputType.number, decoration: const InputDecoration(labelText: 'Amount (৳)')),
              DropdownButton<String>(
                value: gw.isEmpty ? null : gw,
                isExpanded: true,
                items: [for (final m in methods) DropdownMenuItem(value: m, child: Text({'bkash': 'bKash', 'sslcommerz': 'Card / Nagad / Bank', 'mock': 'Test payment'}[m] ?? m))],
                onChanged: (v) => set(() => gw = v ?? gw),
              ),
            ]),
            actions: [
              TextButton(onPressed: () => Navigator.pop(c, false), child: const Text('Cancel')),
              FilledButton(onPressed: () => Navigator.pop(c, true), child: const Text('Continue')),
            ],
          )),
    );
    if (go != true) return;
    try {
      final r = await api.topUp(((double.tryParse(amount.text) ?? 0) * 100).round(), gw);
      final url = r['redirect_url'] as String?;
      if (url != null) await launchUrl(Uri.parse(url), mode: LaunchMode.externalApplication);
    } catch (e) {
      if (mounted) ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(e.toString())));
    }
  }

  @override
  Widget build(BuildContext context) {
    final t = Theme.of(context).textTheme;
    if (bill == null) {
      return Center(child: error == null ? const CircularProgressIndicator() : Text(error!));
    }
    final minutes = (bill!['minutes'] as List<dynamic>? ?? []).where((m) => m['kind'] == 'voice');
    final left = minutes.fold<int>(0, (a, m) => a + (m['seconds_left'] as int)) ~/ 60;
    final bundles = (bill!['available_bundles'] as List<dynamic>? ?? []).where((b) => b['kind'] == 'voice');
    return RefreshIndicator(
      onRefresh: _load,
      child: ListView(padding: const EdgeInsets.all(16), children: [
        Row(children: [
          Expanded(child: Text(bill!['package_name'] ?? '', style: t.titleLarge)),
          IconButton(
              icon: const Icon(Icons.logout),
              onPressed: () async {
                await Store.clearOwner();
                widget.onSignOut();
              }),
        ]),
        Text('${bill!['billing_mode']} · ${bill!['subscription_status']}', style: t.bodySmall),
        const SizedBox(height: 12),
        Row(children: [
          Expanded(child: _kpi(context, 'Wallet', Api.money(bill!['balance_minor'] as num))),
          const SizedBox(width: 12),
          Expanded(child: _kpi(context, 'Minutes left', bill!['billing_mode'] == 'unlimited' ? '∞' : '$left')),
        ]),
        const SizedBox(height: 12),
        FilledButton.icon(onPressed: _topUp, icon: const Icon(Icons.add), label: const Text('Top up')),
        const SizedBox(height: 20),
        Text('Minute packs', style: t.titleMedium),
        for (final b in bundles)
          ListTile(
            contentPadding: EdgeInsets.zero,
            title: Text(b['name']),
            subtitle: Text('${b['validity_days']} days'),
            trailing: TextButton(onPressed: () => _run(() => api.buyBundle(b['code']), 'Minutes added'), child: Text(Api.money(b['price_minor'] as num))),
          ),
        const SizedBox(height: 12),
        Text('Agents', style: t.titleMedium),
        for (final a in agents)
          ListTile(
            contentPadding: EdgeInsets.zero,
            leading: Icon(Icons.headset_mic, color: a['state'] == 'available' ? Colors.green : null),
            title: Text(a['name']),
            subtitle: Text('${a['state']}'.replaceAll('_', ' ')),
            trailing: Switch(
              value: a['state'] == 'available',
              onChanged: (v) => _run(() => api.agentState(a['id'], v ? 'available' : 'logged_out'), 'Agent updated'),
            ),
          ),
        const SizedBox(height: 12),
        Text('Campaigns', style: t.titleMedium),
        for (final c in campaigns)
          ListTile(
            contentPadding: EdgeInsets.zero,
            title: Text(c['name']),
            subtitle: Text('${c['status']} · ${c['stats']['answered']}/${c['stats']['contacts']} answered'),
            trailing: c['status'] == 'running'
                ? TextButton(onPressed: () => _run(() => api.campaignAction(c['id'], 'pause'), 'Paused'), child: const Text('Pause'))
                : (['draft', 'paused'].contains(c['status'])
                    ? TextButton(onPressed: () => _run(() => api.campaignAction(c['id'], 'start'), 'Started'), child: const Text('Start'))
                    : null),
          ),
        const SizedBox(height: 12),
        Text('Recent calls', style: t.titleMedium),
        if (calls.isEmpty) const Padding(padding: EdgeInsets.all(8), child: Text('No calls yet.')),
        for (final c in calls)
          ListTile(
            contentPadding: EdgeInsets.zero,
            dense: true,
            leading: Icon(c['direction'] == 'inbound' ? Icons.call_received : Icons.call_made, size: 18),
            title: Text(c['direction'] == 'inbound' ? '${c['src']}' : '${c['dst']}'),
            subtitle: Text('${c['disposition']} · ${(c['billsec'] as int) ~/ 60}:${((c['billsec'] as int) % 60).toString().padLeft(2, '0')}'),
            trailing: Text(Api.money(c['cost_minor'] as num)),
          ),
      ]),
    );
  }

  Widget _kpi(BuildContext context, String label, String value) => Card(
        child: Padding(
          padding: const EdgeInsets.all(16),
          child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
            Text(label, style: Theme.of(context).textTheme.bodySmall),
            Text(value, style: Theme.of(context).textTheme.headlineSmall?.copyWith(fontWeight: FontWeight.w800)),
          ]),
        ),
      );
}
