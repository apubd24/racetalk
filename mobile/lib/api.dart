import 'dart:convert';

import 'package:http/http.dart' as http;

import 'store.dart';

class ApiError implements Exception {
  final int status;
  final String message;
  ApiError(this.status, this.message);
  @override
  String toString() => message;
}

/// Thin client for the raceTalk API. Public calls need only the base URL; owner calls use the
/// signed-in session and refresh the access token once on 401.
class Api {
  Api(this.base, {this.session});
  final String base;
  OwnerSession? session;

  static String money(num minor) {
    final v = minor / 100;
    return '৳${v.toStringAsFixed(v == v.roundToDouble() ? 0 : 2)}';
  }

  Future<Map<String, dynamic>> _send(String method, String path, {Object? body, Map<String, String>? headers, bool retry = true}) async {
    final h = {'Content-Type': 'application/json', ...?headers};
    if (session != null) h['Authorization'] = 'Bearer ${session!.accessToken}';
    final uri = Uri.parse('$base$path');
    final req = http.Request(method, uri)..headers.addAll(h);
    if (body != null) req.body = jsonEncode(body);
    final res = await http.Response.fromStream(await req.send().timeout(const Duration(seconds: 20)));
    if (res.statusCode == 401 && retry && session != null) {
      final r = await http.post(Uri.parse('$base/public/v1/auth/refresh'),
          headers: {'Content-Type': 'application/json'}, body: jsonEncode({'refresh_token': session!.refreshToken}));
      if (r.statusCode == 200) {
        final j = jsonDecode(r.body) as Map<String, dynamic>;
        session = OwnerSession(base, j['access_token'], j['refresh_token'] ?? session!.refreshToken, session!.name);
        await Store.saveOwner(session!);
        return _send(method, path, body: body, headers: headers, retry: false);
      }
    }
    final j = res.body.isEmpty ? <String, dynamic>{} : jsonDecode(utf8.decode(res.bodyBytes)) as Map<String, dynamic>;
    if (res.statusCode >= 300) {
      final e = j['error'] as Map<String, dynamic>?;
      throw ApiError(res.statusCode, (e?['message'] ?? 'Request failed (${res.statusCode})') as String);
    }
    return j;
  }

  Future<Map<String, dynamic>> get(String p) => _send('GET', p);
  Future<Map<String, dynamic>> post(String p, [Object? b]) => _send('POST', p, body: b ?? {});
  Future<Map<String, dynamic>> post2(String p, Object b, Map<String, String> headers) => _send('POST', p, body: b, headers: headers);

  // ---- phone setup
  Future<Map<String, dynamic>> redeemQr(String token) => post('/public/v1/provision/qr', {'token': token});
  Future<void> registerPush(String deviceKey, String platform, String kind, String token) =>
      _send('POST', '/public/v1/devices/push',
          body: {'platform': platform, 'push_kind': kind, 'push_token': token, 'app_version': '1.2.0'},
          headers: {'X-Device-Key': deviceKey});

  // ---- owner
  Future<OwnerSession> login(String login, String password) async {
    final j = await post('/public/v1/auth/login', {'login': login, 'password': password});
    final user = j['user'] as Map<String, dynamic>? ?? {};
    return OwnerSession(base, j['access_token'], j['refresh_token'], (user['name'] ?? '') as String);
  }

  Future<Map<String, dynamic>> dashboard() => get('/api/v1/dashboard');
  Future<Map<String, dynamic>> billing() => get('/api/v1/billing/summary');
  Future<Map<String, dynamic>> extensions() => get('/api/v1/extensions');
  Future<Map<String, dynamic>> agents() => get('/api/v1/agents');
  Future<Map<String, dynamic>> campaigns() => get('/api/v1/campaigns');
  Future<Map<String, dynamic>> cdrs() => get('/api/v1/cdrs');
  Future<Map<String, dynamic>> campaignAction(String id, String action) => post('/api/v1/campaigns/$id/$action');
  Future<Map<String, dynamic>> agentState(String id, String state) => post('/api/v1/agents/$id/state', {'state': state});
  Future<Map<String, dynamic>> topUp(int amountMinor, String gateway) =>
      post('/api/v1/billing/topup', {'amount_minor': amountMinor, 'gateway': gateway});
  Future<Map<String, dynamic>> buyBundle(String code) => post('/api/v1/billing/bundles/$code/buy', {'pay_with': 'wallet'});
}

/// Parses `racetalk://provision?api=https://api.example&token=...` from the portal QR code.
({String api, String token})? parseProvisionQr(String raw) {
  final u = Uri.tryParse(raw.trim());
  if (u == null || u.scheme != 'racetalk' || u.host != 'provision') return null;
  final api = u.queryParameters['api'], token = u.queryParameters['token'];
  if (api == null || token == null || !(api.startsWith('https://') || api.startsWith('http://'))) return null;
  return (api: api.endsWith('/') ? api.substring(0, api.length - 1) : api, token: token);
}
