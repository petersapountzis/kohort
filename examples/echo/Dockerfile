FROM python:3.13-slim@sha256:8ecf205d1da0963036b80808e1d91b2a92c6eb305ecf9e663b5b4934e33d0f1f
COPY server.py /app/server.py
USER 65532:65532
EXPOSE 8080
CMD ["python", "-B", "-u", "/app/server.py"]
