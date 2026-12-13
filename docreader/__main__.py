"""Run the service without importing the gRPC application in render workers."""

if __name__ == "__main__":
    from docreader.main import main

    main()
