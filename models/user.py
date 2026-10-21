from sqlalchemy import Column, Integer, String
from core.database import Base

class UserModel(Base):
    """
    用户数据库模型。

    统一继承 core.database.Base，
    确保 users 表能够注册到应用统一的 SQLAlchemy metadata。
    """
    __tablename__ = 'users'
    id = Column(Integer, primary_key=True, index=True, autoincrement=True)
    username = Column(String(50), unique=True, index=True, nullable=False)
    hashed_password = Column(String(255), nullable=False)

if __name__=="__main_":
    print(Base.metadata.tables.keys())