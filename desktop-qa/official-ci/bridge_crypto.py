"""Public protocol primitives; no account identity or operational configuration."""
import base64
import datetime as dt
import json
import re
from cryptography.hazmat.primitives import hashes, hmac, padding as sympad
from cryptography.hazmat.primitives.asymmetric import padding
from cryptography.hazmat.primitives.ciphers import Cipher, algorithms, modes

B64=lambda b:base64.b64encode(b).decode('ascii')
UNB64=lambda s:base64.b64decode(s,validate=True)
def stamp():return int(dt.datetime.now(dt.timezone.utc).timestamp())
def dump(value):return json.dumps(value,separators=(',',':'),sort_keys=True).encode()

def decrypt(envelope,key,repo,run,attempt):
    assert set(envelope)=={'context','iv','ciphertext','wrapped','mac'}
    context=json.loads(UNB64(envelope['context']))
    assert context['repo']==repo and context['run_id']==run and context['attempt']==attempt
    assert context['stage']=='challenge' and stamp()<context['expires']<=stamp()+600
    material=key.decrypt(UNB64(envelope['wrapped']),padding.OAEP(mgf=padding.MGF1(hashes.SHA256()),algorithm=hashes.SHA256(),label=None))
    assert len(material)==64
    signed='.'.join(envelope[k] for k in ('context','iv','ciphertext')).encode('ascii')
    check=hmac.HMAC(material[32:],hashes.SHA256());check.update(signed);check.verify(UNB64(envelope['mac']))
    dec=Cipher(algorithms.AES(material[:32]),modes.CBC(UNB64(envelope['iv']))).decryptor()
    raw=dec.update(UNB64(envelope['ciphertext']))+dec.finalize()
    unpad=sympad.PKCS7(128).unpadder();value=json.loads(unpad.update(raw)+unpad.finalize())
    assert set(value)=={'user_code','verify_url','challenge','context'} and value['context']==context
    assert re.fullmatch(r'[A-Z2-9]{4}-[A-Z2-9]{4}',value['user_code'])
    assert value['verify_url']=='https://login.aichat.diy/desktop?code='+value['user_code']
    assert re.fullmatch(r'[a-f0-9]{64}',value['challenge'])
    return value

def sign(key,payload):
    raw=dump(payload)
    signature=key.sign(raw,padding.PSS(mgf=padding.MGF1(hashes.SHA256()),salt_length=32),hashes.SHA256())
    return {'payload':B64(raw),'signature':B64(signature)}
