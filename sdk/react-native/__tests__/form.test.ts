import { encodeForm, formDecode, formEscape, parseForm, parseFragment, parseQuery } from '../src/form';

describe('form encoding (Go url.Values)', () => {
  it('escapes space as + and reserves nothing else but A-Za-z0-9-._~', () => {
    expect(formEscape('a b')).toBe('a+b');
    expect(formEscape('100%')).toBe('100%25');
    expect(formEscape('a+b&c=d/e?f#g')).toBe('a%2Bb%26c%3Dd%2Fe%3Ff%23g');
    expect(formEscape('-._~')).toBe('-._~');
    expect(formEscape('é')).toBe('%C3%A9');
    expect(formEscape('世界')).toBe('%E4%B8%96%E7%95%8C');
  });

  it('sorts keys, escapes values and leaves undefined out', () => {
    expect(encodeForm({ b: 'x y', a: 'z', c: undefined, 'd/e': '+' })).toBe('a=z&b=x+y&d%2Fe=%2B');
  });

  it('decodes + as space and percent-escapes, round tripping arbitrary text', () => {
    expect(formDecode('a+b%21%20%25%2B%26%3D')).toBe('a b! %+&=');
    expect(formDecode('%C3%A9%E4%B8%96')).toBe('é世');
    const value = 'p@ss w0rd + 100% & / =?#';
    expect(formDecode(formEscape(value))).toBe(value);
  });

  it('is lenient with a bad escape', () => {
    expect(formDecode('100%zz')).toBe('100%zz');
  });

  it('parses pairs like url.ParseQuery: first = splits, later keys win, empty pairs skipped', () => {
    expect(parseForm('a=1&b=x=y&a=2&&c')).toEqual({ a: '2', b: 'x=y', c: '' });
    expect(parseForm('code=abc+def&state=s%20t')).toEqual({ code: 'abc def', state: 's t' });
  });

  it('parseQuery drops the fragment and decode is form-style', () => {
    expect(parseQuery('gg.ai.chat:/oauth/callback?code=a+b&state=s#access_token=leak')).toEqual({ code: 'a b', state: 's' });
    expect(parseQuery('https://x.example/path')).toEqual({});
  });

  it('parseFragment reads token-style fragments', () => {
    expect(parseFragment('gg.ai.chat:/oauth/callback#access_token=at&expires_in=3600')).toEqual({ access_token: 'at', expires_in: '3600' });
    expect(parseFragment('gg.ai.chat:/oauth/callback?code=x')).toEqual({});
  });
});
