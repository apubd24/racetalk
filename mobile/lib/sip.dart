import 'package:flutter/foundation.dart';
import 'package:sip_ua/sip_ua.dart';

import 'store.dart';

/// Wraps sip_ua: registers the extension over WSS (Kamailio edge) and exposes call state to the UI.
class SipService extends ChangeNotifier implements SipUaHelperListener {
  SipService() {
    helper.addSipUaHelperListener(this);
  }

  final SIPUAHelper helper = SIPUAHelper();
  SipAccount? account;
  RegistrationStateEnum registration = RegistrationStateEnum.NONE;
  String? lastError;
  Call? current;
  CallStateEnum callState = CallStateEnum.NONE;
  bool muted = false, held = false, speaker = false;

  /// Set when the user answered on the system call screen; the next incoming INVITE before this
  /// time is answered automatically.
  DateTime? autoAnswerUntil;
  VoidCallback? onIncoming, onEnded;

  bool get registered => registration == RegistrationStateEnum.REGISTERED;

  Future<void> start(SipAccount a) async {
    account = a;
    final s = UaSettings()
      ..transportType = TransportType.WS
      ..webSocketUrl = a.wssUrl
      ..uri = 'sip:${a.username}@${a.domain}'
      ..authorizationUser = a.username
      ..password = a.password
      ..realm = a.realm
      ..displayName = a.displayName.isEmpty ? a.extension : a.displayName
      ..userAgent = 'raceTalk-mobile/1.2' // the server recognises the app by this prefix
      ..register = true
      ..register_expires = 300
      ..dtmfMode = DtmfMode.RFC2833;
    s.webSocketSettings.allowBadCertificate = false;
    await helper.start(s);
  }

  void stop() {
    if (helper.registered) helper.unregister();
    helper.stop();
    registration = RegistrationStateEnum.NONE;
    notifyListeners();
  }

  Future<bool> dial(String number) async {
    final target = number.replaceAll(RegExp(r'[^0-9*#+]'), '');
    if (target.isEmpty || account == null) return false;
    return helper.call('sip:$target@${account!.domain}', voiceOnly: true);
  }

  void answer() => current?.answer(helper.buildCallOptions(true));
  void hangup() => current?.hangup({'status_code': 603});
  void dtmf(String d) => current?.sendDTMF(d);

  void toggleMute() {
    if (current == null) return;
    muted ? current!.unmute(true, false) : current!.mute(true, false);
    muted = !muted;
    notifyListeners();
  }

  void toggleHold() {
    if (current == null) return;
    held ? current!.unhold() : current!.hold();
    held = !held;
    notifyListeners();
  }

  // ---- SipUaHelperListener
  @override
  void registrationStateChanged(RegistrationState state) {
    registration = state.state ?? RegistrationStateEnum.NONE;
    lastError = state.cause?.cause;
    notifyListeners();
  }

  @override
  void transportStateChanged(TransportState state) => notifyListeners();

  @override
  void callStateChanged(Call call, CallState state) {
    if (state.state == CallStateEnum.CALL_INITIATION) {
      current = call;
      muted = held = false;
      if (call.direction == 'INCOMING') {
        final until = autoAnswerUntil;
        if (until != null && DateTime.now().isBefore(until)) {
          autoAnswerUntil = null;
          answer();
          onIncoming?.call();
        }
      }
    }
    callState = state.state;
    if (state.state == CallStateEnum.ENDED || state.state == CallStateEnum.FAILED) {
      current = null;
      onEnded?.call();
    }
    notifyListeners();
  }

  @override
  void onNewMessage(SIPMessageRequest msg) {}
  @override
  void onNewNotify(Notify ntf) {}
  @override
  void onNewReinvite(ReInvite event) {}
}
