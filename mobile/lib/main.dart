import 'package:material_ui/material_ui.dart';

import 'push.dart';
import 'screens/owner.dart';
import 'screens/phone.dart';
import 'screens/welcome.dart';
import 'sip.dart';
import 'store.dart';

final sip = SipService();
final pushSvc = PushService(sip);

void main() {
  WidgetsFlutterBinding.ensureInitialized();
  runApp(const RaceTalkApp());
}

class RaceTalkApp extends StatelessWidget {
  const RaceTalkApp({super.key});

  @override
  Widget build(BuildContext context) {
    final scheme = ColorScheme.fromSeed(seedColor: const Color(0xFF1E5EFF));
    return MaterialApp(
      title: 'raceTalk',
      debugShowCheckedModeBanner: false,
      theme: ThemeData(colorScheme: scheme, useMaterial3: true),
      darkTheme: ThemeData(colorScheme: ColorScheme.fromSeed(seedColor: const Color(0xFF1E5EFF), brightness: Brightness.dark), useMaterial3: true),
      home: const Home(),
    );
  }
}

/// Bottom tabs: Phone (softphone for this extension) and Account (owner tools).
/// With nothing set up yet, shows the welcome screen.
class Home extends StatefulWidget {
  const Home({super.key});
  @override
  State<Home> createState() => _HomeState();
}

class _HomeState extends State<Home> with WidgetsBindingObserver {
  int tab = 0;
  bool loading = true;
  SipAccount? account;
  OwnerSession? owner;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _load();
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  Future<void> _load() async {
    account = await Store.sip();
    owner = await Store.owner();
    if (account != null && !sip.registered) await sip.start(account!);
    if (account != null) pushSvc.start(account!);
    if (mounted) setState(() => loading = false);
  }

  // With push set up, the app gives up its SIP registration in the background (the server then
  // wakes it by push), and registers again when it comes back. A call in progress keeps it.
  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    final a = account;
    if (a == null || !pushSvc.enabled) return;
    if (state == AppLifecycleState.paused && sip.current == null && sip.autoAnswerUntil == null) {
      sip.stop();
    } else if (state == AppLifecycleState.resumed && !sip.registered) {
      sip.start(a);
    }
  }

  @override
  Widget build(BuildContext context) {
    if (loading) return const Scaffold(body: Center(child: CircularProgressIndicator()));
    if (account == null && owner == null) return WelcomeScreen(onDone: _load);
    final pages = [
      account == null ? WelcomeScreen(onDone: _load, phoneOnly: true) : PhoneScreen(onReset: _load),
      owner == null ? OwnerLogin(onDone: _load) : OwnerScreen(session: owner!, onSignOut: _load),
    ];
    return Scaffold(
      body: SafeArea(child: pages[tab]),
      bottomNavigationBar: NavigationBar(
        selectedIndex: tab,
        onDestinationSelected: (i) => setState(() => tab = i),
        destinations: const [
          NavigationDestination(icon: Icon(Icons.dialpad), label: 'Phone'),
          NavigationDestination(icon: Icon(Icons.account_balance_wallet_outlined), label: 'Account'),
        ],
      ),
    );
  }
}
