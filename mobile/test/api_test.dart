import 'package:flutter_test/flutter_test.dart';
import 'package:racetalk/api.dart';

void main() {
  test('parses the portal QR payload', () {
    final p = parseProvisionQr('racetalk://provision?api=https://api.racetalk.example/&token=abc123');
    expect(p, isNotNull);
    expect(p!.api, 'https://api.racetalk.example');
    expect(p.token, 'abc123');
  });

  test('rejects other QR codes', () {
    expect(parseProvisionQr('https://example.com'), isNull);
    expect(parseProvisionQr('racetalk://provision?api=ftp://x&token=a'), isNull);
  });

  test('formats money in BDT', () {
    expect(Api.money(150000), '৳1500');
    expect(Api.money(4550), '৳45.50');
  });
}
