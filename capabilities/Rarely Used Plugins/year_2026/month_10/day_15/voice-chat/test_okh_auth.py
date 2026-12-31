# 跑法：python3 test_okh_auth.py （没有 pytest 依赖）
import os
import tempfile
from okh_auth import instance_token, okh_headers

root = tempfile.mkdtemp()
os.environ["OKHUMAN_DATA_ROOT"] = root
d = os.path.join(root, "okhuman-1845")
os.makedirs(d)
with open(os.path.join(d, "auth-token"), "w") as f:
    f.write("tok-1845\n")  # 实例写的不带换行，这里故意带：用时要裁掉

assert okh_headers("http://127.0.0.1:1845/enqueue") == {"Authorization": "Bearer tok-1845"}, okh_headers("http://127.0.0.1:1845")
assert instance_token("http://127.0.0.1:1849/enqueue")[1].endswith("okhuman-1849/auth-token")
assert okh_headers("http://127.0.0.1:1849/enqueue") == {}, "取不到就不带头（旧实例不鉴权）"
assert okh_headers("http://127.0.0.1/enqueue") == {}, "URL 不带端口：定位不到，也不许报错"
print("ok")
