"""Ephemeral encrypted rendezvous, no transports or production credentials."""
import base64
import json
import time
from cryptography.hazmat.primitives import hashes,hmac,padding,serialization
from cryptography.hazmat.primitives.asymmetric import rsa,padding as ap
from cryptography.hazmat.primitives.ciphers import Cipher,algorithms,modes
import os

def b64(raw):return base64.b64encode(raw).decode('ascii')
def un64(value):return base64.b64decode(value,validate=True)
def dump(value):return json.dumps(value,separators=(',',':'),sort_keys=True).encode('utf-8')
def public(key):
    n=key.public_key().public_numbers()
    return b64(dump({k:b64(v.to_bytes((v.bit_length()+7)//8,'big')) for k,v in [('n',n.n),('e',n.e)]}))
def load_public(value):
    p=json.loads(un64(value));assert set(p)=={'n','e'}
    n=int.from_bytes(un64(p['n']),'big');e=int.from_bytes(un64(p['e']),'big')
    assert 3072<=n.bit_length()<=4096 and e==65537
    return rsa.RSAPublicNumbers(e,n).public_key()
def encrypt(value,key,context):
    material=os.urandom(64);iv=os.urandom(16)
    pad=padding.PKCS7(128).padder();raw=pad.update(dump(value))+pad.finalize()
    cipher=Cipher(algorithms.AES(material[:32]),modes.CBC(iv)).encryptor()
    result={'context':b64(dump(context)),'iv':b64(iv),'ciphertext':b64(cipher.update(raw)+cipher.finalize()),
            'wrapped':b64(key.encrypt(material,ap.OAEP(mgf=ap.MGF1(hashes.SHA256()),algorithm=hashes.SHA256(),label=None)))}
    mac=hmac.HMAC(material[32:],hashes.SHA256());mac.update('.'.join(result[k] for k in ('context','iv','ciphertext')).encode())
    result['mac']=b64(mac.finalize());return result
def decrypt(envelope,key,expected):
    assert set(envelope)=={'context','iv','ciphertext','wrapped','mac'}
    context=json.loads(un64(envelope['context']))
    assert all(context.get(k)==v for k,v in expected.items())
    assert time.time()<context['expires']<=time.time()+600
    material=key.decrypt(un64(envelope['wrapped']),ap.OAEP(mgf=ap.MGF1(hashes.SHA256()),algorithm=hashes.SHA256(),label=None))
    assert len(material)==64
    mac=hmac.HMAC(material[32:],hashes.SHA256());mac.update('.'.join(envelope[k] for k in ('context','iv','ciphertext')).encode());mac.verify(un64(envelope['mac']))
    cipher=Cipher(algorithms.AES(material[:32]),modes.CBC(un64(envelope['iv']))).decryptor()
    padded=cipher.update(un64(envelope['ciphertext']))+cipher.finalize()
    unpad=padding.PKCS7(128).unpadder();return json.loads(unpad.update(padded)+unpad.finalize())
def sign(value,key):
    raw=dump(value)
    return {'payload':b64(raw),'signature':b64(key.sign(raw,ap.PSS(mgf=ap.MGF1(hashes.SHA256()),salt_length=32),hashes.SHA256()))}
def verify(envelope,key):
    assert set(envelope)=={'payload','signature'}
    raw=un64(envelope['payload']);key.verify(un64(envelope['signature']),raw,ap.PSS(mgf=ap.MGF1(hashes.SHA256()),salt_length=32),hashes.SHA256())
    return json.loads(raw)
